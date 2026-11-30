package alice

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"openquasar/compatibility/uniproxy"
)

const (
	opusTTSFramesQueue       = 256
	opusTTSPCMQueue          = 64
	opusTTSPCMFormat         = "audio/x-pcm;rate=16000;channels=1"
	opusTTSNoProgress        = 10 * time.Second
	opusTTSFramesBudgetBytes = 512 * 1024
	opusTTSBatchBytes        = 4096
)

var (
	errOpusNoProgress  = errors.New("opus tts: no progress")
	errOpusCongestion  = errors.New("opus tts: input budget exceeded")
	errOpusDrain       = errors.New("opus tts: backend returned before PCM EOF")
	errOpusPumpStopped = errors.New("opus tts: stop pump after backend return")
)

type opusTTSPlayback struct {
	ctx      context.Context
	frames   chan []byte
	pcmCh    chan []byte
	progress chan struct{}
	dec      *uniproxy.OpusTTSDecoder

	// Every producer, including the periodic flush, enqueues under this lock.
	feedMu      sync.Mutex
	feedBuf     []byte
	inputEnded  bool
	queuedBytes atomic.Int64
	overflowed  atomic.Bool
	lostBytes   atomic.Int64
}

func newOpusTTSPlayback(ctx context.Context) (*opusTTSPlayback, error) {
	st := &opusTTSPlayback{
		ctx:      ctx,
		frames:   make(chan []byte, opusTTSFramesQueue),
		pcmCh:    make(chan []byte, opusTTSPCMQueue),
		progress: make(chan struct{}, 1),
	}
	dec, err := uniproxy.NewOpusTTSDecoder(st.pushPCM)
	if err != nil {
		return nil, err
	}
	st.dec = dec
	return st, nil
}

func (o *opusTTSPlayback) noteProgress() {
	select {
	case o.progress <- struct{}{}:
	default:
	}
}

func (o *opusTTSPlayback) feed(chunk []byte) {
	o.feedMu.Lock()
	defer o.feedMu.Unlock()
	if o.inputEnded {
		if o.Overflowed() {
			o.lostBytes.Add(int64(len(chunk)))
		}
		return
	}
	if o.ctx.Err() != nil || len(chunk) == 0 {
		return
	}
	if o.queuedBytes.Load()+int64(len(chunk)) > opusTTSFramesBudgetBytes {
		o.overflowed.Store(true)
		o.lostBytes.Add(int64(len(chunk)))
		o.endInputLocked()
		return
	}
	o.queuedBytes.Add(int64(len(chunk)))
	for len(chunk) != 0 {
		if o.feedBuf == nil {
			o.feedBuf = make([]byte, 0, opusTTSBatchBytes)
		}
		n := min(len(chunk), opusTTSBatchBytes-len(o.feedBuf))
		o.feedBuf = append(o.feedBuf, chunk[:n]...)
		chunk = chunk[n:]
		if len(o.feedBuf) == opusTTSBatchBytes && !o.flushLocked() {
			o.queuedBytes.Add(-int64(len(chunk)))
			o.lostBytes.Add(int64(len(chunk)))
			o.endInputLocked()
			return
		}
	}
	// Once PCM backs up, only reads from the sink count as progress.
	if len(o.pcmCh) == 0 {
		o.noteProgress()
	}
}

func (o *opusTTSPlayback) flushLocked() bool {
	if len(o.feedBuf) == 0 {
		return true
	}
	batch := o.feedBuf
	o.feedBuf = nil
	select {
	case o.frames <- batch:
		return true
	default:
		o.queuedBytes.Add(-int64(len(batch)))
		o.lostBytes.Add(int64(len(batch)))
		o.overflowed.Store(true)
		return false
	}
}

func (o *opusTTSPlayback) endInputLocked() {
	if !o.inputEnded {
		o.flushLocked()
		o.inputEnded = true
		close(o.frames)
	}
}

func (o *opusTTSPlayback) endInput() {
	o.feedMu.Lock()
	defer o.feedMu.Unlock()
	o.endInputLocked()
}

func (o *opusTTSPlayback) inputClosed() bool {
	o.feedMu.Lock()
	defer o.feedMu.Unlock()
	return o.inputEnded
}

func (o *opusTTSPlayback) Overflowed() bool { return o.overflowed.Load() }
func (o *opusTTSPlayback) LostBytes() int64 { return o.lostBytes.Load() }

func (o *opusTTSPlayback) pushPCM(pcm []int16) error {
	if err := context.Cause(o.ctx); err != nil {
		return err
	}
	b := make([]byte, len(pcm)*2)
	for i, s := range pcm {
		binary.LittleEndian.PutUint16(b[i*2:], uint16(s))
	}
	select {
	case o.pcmCh <- b:
		return nil
	case <-o.ctx.Done():
		return context.Cause(o.ctx)
	}
}

func (o *opusTTSPlayback) pump() error {
	defer close(o.pcmCh)
	flush := time.NewTicker(50 * time.Millisecond)
	defer flush.Stop()
	for o.ctx.Err() == nil {
		select {
		case <-o.ctx.Done():
		case <-flush.C:
			o.feedMu.Lock()
			if !o.inputEnded && !o.flushLocked() {
				o.endInputLocked()
			}
			o.feedMu.Unlock()
		case batch, ok := <-o.frames:
			if !ok {
				if o.Overflowed() {
					return errOpusCongestion
				}
				return o.dec.Finish()
			}
			if err := o.dec.Write(batch); err != nil {
				return err
			}
			o.queuedBytes.Add(-int64(len(batch)))
			if o.dec.IsEOS() {
				o.endInput()
				if o.Overflowed() {
					return errOpusCongestion
				}
				return o.dec.Finish()
			}
		}
	}
	return context.Cause(o.ctx)
}

type pcmQueueReader struct {
	o      *opusTTSPlayback
	rest   []byte
	cancel context.CancelCauseFunc
	eof    atomic.Bool
}

func (r *pcmQueueReader) Close() error {
	r.cancel(context.Canceled)
	return nil
}

func (r *pcmQueueReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if err := context.Cause(r.o.ctx); err != nil {
		return 0, err
	}
	if len(r.rest) == 0 {
		select {
		case chunk, ok := <-r.o.pcmCh:
			if !ok {
				r.eof.Store(true)
				return 0, io.EOF
			}
			r.rest = chunk
		case <-r.o.ctx.Done():
			return 0, context.Cause(r.o.ctx)
		}
	}
	n := copy(p, r.rest)
	r.rest = r.rest[n:]
	r.o.noteProgress()
	return n, nil
}

// stalled watches both production and backend drain. Only activity recorded
// by noteProgress can extend the interval.
func (o *opusTTSPlayback) stalled(stop <-chan struct{}, interval time.Duration) bool {
	timer := time.NewTimer(interval)
	defer timer.Stop()
	for {
		select {
		case <-stop:
			return false
		case <-o.ctx.Done():
			return false
		case <-o.progress:
			timer.Reset(interval)
		case <-timer.C:
			select {
			case <-o.progress:
				timer.Reset(interval)
			default:
				return o.ctx.Err() == nil
			}
		}
	}
}

// playOpusTTS waits for PCM EOF and the backend drain. A stopped or stalled
// backend cancels the pump.
func (c *Coordinator) playOpusTTS(st *ttsStream) error {
	o := st.opus
	pumpDone := make(chan error, 1)
	go func() { pumpDone <- o.pump() }()
	stopWatch := make(chan struct{})
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		if o.stalled(stopWatch, opusTTSNoProgress) {
			st.playCancel(errOpusNoProgress)
		}
	}()

	reader := &pcmQueueReader{o: o, cancel: st.playCancel}
	playbackErr := c.stream.PlayReaderStream(o.ctx, reader, opusTTSPCMFormat)
	if playbackErr == nil && !reader.eof.Load() {
		playbackErr = errOpusDrain
	}
	close(stopWatch)
	<-watchDone
	cause := context.Cause(o.ctx)
	st.playCancel(errOpusPumpStopped)
	pumpErr := <-pumpDone
	if errors.Is(pumpErr, errOpusPumpStopped) {
		pumpErr = nil
	}
	err := errors.Join(st.inputErr, playbackErr, pumpErr, cause)
	if cause := context.Cause(st.ctx); cause != nil {
		return cause
	}
	if o.Overflowed() {
		c.lg.Printf("[alice] opus tts %d: CONGESTION: %d input bytes discarded", st.id, o.LostBytes())
	}
	return err
}
