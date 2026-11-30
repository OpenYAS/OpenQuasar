package multiroom

import (
	"context"
	"errors"
	"math"
	"time"
)

// DefaultPCMFramePeriod keeps 48 kHz stereo S16_LE frames at 960 bytes so full
// OQPM v1 datagrams (52 B header + 960 B PCM + 32 B HMAC = 1044 B) remain below
// both the 1280 B IPv6 minimum MTU and 1500 B Ethernet MTU without fragmentation.
const DefaultPCMFramePeriod = 5 * time.Millisecond

const (
	pcmFramePeriod = DefaultPCMFramePeriod
	maxOutputDelay = 1000 * time.Millisecond
	minOutputDelay = -500 * time.Millisecond
)

var errPCMDiscontinuity = errors.New("multiroom PCM discontinuity: start a new stream")

// pcmStream describes one stream using interleaved S16_LE frames.
// frames == 0 indicates a continuous live stream bounded by ctx cancellation or close.
type pcmStream struct {
	id            uint64
	startNs       int64
	rate          int
	channels      int
	frames        uint64
	outputDelayNs int64
}

type pcmFrame struct {
	streamID uint64
	sequence uint64
	atNs     int64
	samples  []byte
}

type pcmPlayoutStats struct {
	frames uint64
	lost   uint64
}

func (s pcmStream) presentationTime(sequence uint64) (int64, bool) {
	if sequence == 0 {
		return 0, false
	}
	delta := sequence - 1
	maxSteps := uint64((math.MaxInt64 - s.startNs) / int64(pcmFramePeriod))
	if s.startNs < 0 || delta > maxSteps {
		return 0, false
	}
	return s.startNs + int64(delta)*int64(pcmFramePeriod), true
}

// schedulePCM runs one playout session and fills packet loss with silence.
// A large clock correction returns a discontinuity instead of replaying a burst
// of expired frames. The transport owner can restart with a fresh stream ID.
func schedulePCM(ctx context.Context, stream pcmStream, incoming <-chan pcmFrame,
	clock *ClockSyncEstimator, now func() int64, output func([]byte) error) (pcmPlayoutStats, error) {
	var result pcmPlayoutStats
	if stream.id == 0 || stream.frames > maxPCMStreamFrames ||
		(stream.rate != 16000 && stream.rate != 48000) ||
		(stream.channels != 1 && stream.channels != 2) ||
		stream.startNs < 0 ||
		(stream.frames > 0 && stream.startNs > math.MaxInt64-int64(stream.frames)*int64(pcmFramePeriod)) ||
		stream.outputDelayNs < int64(minOutputDelay) || stream.outputDelayNs > int64(maxOutputDelay) ||
		clock == nil || !clock.Stats().Converged || output == nil {
		return result, errors.New("invalid multiroom PCM stream or unsynchronized clock")
	}
	if now == nil {
		now = func() int64 { return time.Now().UnixNano() }
	}
	frameBytes := (stream.rate / 200) * stream.channels * 2
	silence := make([]byte, frameBytes)
	jitter := NewJitterBuffer(defaultJitterCapacity, 0)
	var payloads [defaultJitterCapacity][]byte
	initialOffset := clock.Stats().EstimatedOffsetNs
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()

	live := stream.frames == 0
	var maxReceivedSeq uint64
	streamClosed := false

	for {
		if streamClosed && live && expectedAfterDrain(result.frames+1, maxReceivedSeq) {
			break
		}
		if !live && result.frames >= stream.frames {
			break
		}
		if err := ctx.Err(); err != nil {
			return result, err
		}
		expected := result.frames + 1
		offset := clock.Stats().EstimatedOffsetNs
		rawPresentation, ok := stream.presentationTime(expected)
		if !ok {
			return result, errPCMDiscontinuity
		}
		presentation := rawPresentation - stream.outputDelayNs
		wait := time.Duration(presentation - (now() + offset))
		maxJump := DefaultMaxResyncJumpMs * time.Millisecond
		if wait < -maxJump || time.Duration(offset-initialOffset) > maxJump ||
			time.Duration(initialOffset-offset) > maxJump {
			return result, errPCMDiscontinuity
		}
		if wait <= 0 {
			pcm := silence
			slot := expected % defaultJitterCapacity
			if ready := jitter.PopReady(rawPresentation); len(ready) > 0 && ready[len(ready)-1].Seq == expected {
				pcm = payloads[slot]
			} else {
				result.lost++
			}
			payloads[slot] = nil
			if err := ctx.Err(); err != nil {
				return result, err
			}
			if err := output(pcm); err != nil {
				return result, err
			}
			result.frames++
			continue
		}
		timer.Reset(wait)
		select {
		case <-ctx.Done():
			return result, ctx.Err()
		case <-timer.C:
		case frame, ok := <-incoming:
			if !ok {
				incoming = nil
				streamClosed = true
				continue
			}
			atExpected, validAt := stream.presentationTime(frame.sequence)
			if frame.streamID != stream.id || frame.sequence < expected ||
				(!live && frame.sequence > stream.frames) ||
				frame.sequence-expected >= defaultJitterCapacity ||
				!validAt || frame.atNs != atExpected || len(frame.samples) != frameBytes {
				continue
			}
			if frame.sequence > maxReceivedSeq {
				maxReceivedSeq = frame.sequence
			}
			if jitter.Push(BufferedPacket{
				Seq: frame.sequence, PlayAtNs: frame.atNs, PayloadLen: frameBytes,
			}) {
				payloads[frame.sequence%defaultJitterCapacity] = append([]byte(nil), frame.samples...)
			}
		}
	}
	return result, nil
}

func expectedAfterDrain(nextSeq, maxReceived uint64) bool {
	return nextSeq > maxReceived
}
