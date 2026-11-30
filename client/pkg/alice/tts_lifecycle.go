package alice

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"openquasar/compatibility/uniproxy"
)

const maxTTSResults = 64

var errTTSAnnounceTimeout = errors.New("alice: timed out waiting for TTS announcement")

// announceTTS admits the newest response immediately, but starts a playback
// worker only when the previous backend has returned. There is at most one
// playing response and one pending response, even under rapid replacement.
func (c *Coordinator) announceTTS(parent context.Context, id uint32, format, ref string, messageID ...string) *ttsResult {
	if format == "" {
		format = "audio/opus"
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || id == 0 || len(ref) > 512 {
		return nil
	}
	key := ttsKey{ref, id}
	_, abandonedID := c.abandonedTTS[key]
	_, abandonedRef := c.abandonedTTS[ttsKey{ref, 0}]
	if abandonedID || abandonedRef {
		if st := c.streams[id]; st != nil && !st.started {
			c.removeTTSLocked(st)
		}
		return nil
	}
	var announcement string
	if len(messageID) > 0 && len(messageID[0]) <= 512 {
		announcement = messageID[0]
	}
	if cached := c.ttsResults[key]; ref != "" && announcement != "" && cached != nil && cached.announcement == announcement {
		return cached
	}
	if existing := c.streams[id]; existing != nil && existing.started {
		if existing.opus == nil && strings.Contains(strings.ToLower(format), "opus") {
			playCtx, cancel := context.WithCancelCause(existing.ctx)
			existing.playCancel = cancel
			if opus, err := newOpusTTSPlayback(playCtx); err == nil {
				existing.opus = opus
				opus.feed(existing.buf.Bytes())
				existing.buf = bytes.Buffer{}
				if existing.ended {
					opus.endInput()
				}
			}
		}
		if announcement == "" && existing.ref == ref && !existing.ended &&
			(existing.opus == nil || !existing.opus.inputClosed()) {
			return existing.result
		}
	}
	if c.ttsPending != nil {
		c.ttsPending.cancel(context.Canceled)
		c.finishTTSLocked(c.ttsPending, context.Canceled)
		c.ttsPending = nil
	}
	if c.ttsPlaying != nil {
		c.ttsPlaying.cancel(context.Canceled)
		c.removeTTSLocked(c.ttsPlaying)
	}
	st := c.streams[id]
	if st == nil && len(c.streams) >= maxTTSStreams {
		// Announcement takes precedence over an unannounced audio buffer.
		for _, candidate := range c.streams {
			if !candidate.started {
				c.removeTTSLocked(candidate)
				break
			}
		}
	}
	st = c.streamLocked(id)
	if st == nil {
		return nil
	}
	delete(c.finishedTTS, id)
	st.expiry.Stop()
	if parent == nil {
		parent = c.ctx
	}
	st.ctx, st.cancel = context.WithCancelCause(parent)
	st.ref, st.format, st.started = ref, format, true
	c.ttsOrder++
	st.result = &ttsResult{done: make(chan struct{}), order: c.ttsOrder, announcement: announcement}
	if ref != "" {
		c.ttsResults[key] = st.result
	}
	if strings.Contains(strings.ToLower(format), "opus") {
		var playCtx context.Context
		playCtx, st.playCancel = context.WithCancelCause(st.ctx)
		opus, err := newOpusTTSPlayback(playCtx)
		if err != nil {
			st.cancel(err)
			c.finishTTSLocked(st, err)
			return st.result
		}
		st.opus = opus
		opus.feed(st.buf.Bytes())
		st.buf = bytes.Buffer{}
		if st.ended {
			opus.endInput()
		}
	}
	c.ttsPending = st
	c.notifyTTSLocked()
	if !c.ttsWorker {
		c.ttsWorker = true
		c.ttsWorkers.Add(1)
		go c.runTTS()
	}
	return st.result
}

func (c *Coordinator) runTTS() {
	defer c.ttsWorkers.Done()
	for {
		c.mu.Lock()
		st := c.ttsPending
		if st == nil {
			c.ttsWorker = false
			c.mu.Unlock()
			return
		}
		c.ttsPending, c.ttsPlaying = nil, st
		c.mu.Unlock()

		err := context.Cause(st.ctx)
		if err == nil {
			release := c.acquireSuppression()
			if st.opus != nil {
				err = c.playOpusTTS(st)
			} else {
				err = c.playTTS(st)
			}
			release()
		}
		if err == nil {
			err = context.Cause(st.ctx)
		}
		if err != nil && !errors.Is(err, context.Canceled) {
			c.lg.Printf("[alice] TTS stream %d: %v", st.id, err)
		}
		st.cancel(context.Canceled)
		c.mu.Lock()
		c.ttsPlaying = nil
		c.finishTTSLocked(st, err)
		c.mu.Unlock()
	}
}

func (c *Coordinator) removeTTSLocked(st *ttsStream) {
	if c.streams[st.id] != st {
		return
	}
	st.expiry.Stop()
	delete(c.streams, st.id)
	if len(c.finishedTTS) >= 512 {
		for id := range c.finishedTTS {
			delete(c.finishedTTS, id)
			break
		}
	}
	c.finishedTTS[st.id] = struct{}{}
}

func (c *Coordinator) finishTTSLocked(st *ttsStream, err error) {
	c.removeTTSLocked(st)
	st.buf = bytes.Buffer{}
	st.result.err = err
	close(st.result.done)
	key := ttsKey{st.ref, st.id}
	if st.ref != "" && c.ttsResults[key] == st.result {
		// A ref can be reused within a turn. Remove an older record without
		// evicting the result for the newer generation.
		for i, ref := range c.ttsFinished {
			if ref == key {
				c.ttsFinished = append(c.ttsFinished[:i], c.ttsFinished[i+1:]...)
				break
			}
		}
		if len(c.ttsFinished) == maxTTSResults {
			delete(c.ttsResults, c.ttsFinished[0])
			c.ttsFinished = c.ttsFinished[1:]
		}
		c.ttsFinished = append(c.ttsFinished, key)
	}
	c.notifyTTSLocked()
}

func (c *Coordinator) notifyTTSLocked() {
	close(c.ttsChanged)
	c.ttsChanged = make(chan struct{})
}

func (c *Coordinator) cancelTTSLocked(cause error) {
	if c.ttsPlaying != nil {
		c.ttsPlaying.cancel(cause)
	}
	if c.ttsPending != nil {
		c.ttsPending.cancel(cause)
		c.finishTTSLocked(c.ttsPending, cause)
		c.ttsPending = nil
	}
	for _, st := range c.streams {
		c.removeTTSLocked(st)
	}
	c.notifyTTSLocked()
}

// Remember a wait that ended before its announcement, so a late reply does
// not start playback after the caller has already timed out or canceled.
func (c *Coordinator) abandonTTSWait(ref string, id uint32, lifetime context.Context) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || ref == "" || len(ref) > 512 || (lifetime != nil && lifetime.Err() != nil) {
		return
	}
	if c.abandonedTTS == nil {
		c.abandonedTTS = make(map[ttsKey]struct{})
	}
	key := ttsKey{ref, id}
	if _, exists := c.abandonedTTS[key]; !exists && len(c.abandonedTTS) == maxTTSResults {
		for old := range c.abandonedTTS {
			delete(c.abandonedTTS, old)
			break
		}
	}
	c.abandonedTTS[key] = struct{}{}
	c.cancelMatchingTTSLocked(func(st *ttsStream) bool {
		return st.ref == ref && (id == 0 || st.id == id)
	})
}

// Cancel only the generation that the caller was waiting on.
func (c *Coordinator) cancelTTSResult(result *ttsResult) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cancelMatchingTTSLocked(func(st *ttsStream) bool { return st.result == result })
}

func (c *Coordinator) cancelMatchingTTSLocked(matches func(*ttsStream) bool) {
	if st := c.ttsPlaying; st != nil && matches(st) {
		st.cancel(context.Canceled)
	}
	if st := c.ttsPending; st != nil && matches(st) {
		st.cancel(context.Canceled)
		c.finishTTSLocked(st, context.Canceled)
		c.ttsPending = nil
	}
}

func (c *Coordinator) waitReplyTTS(ctx, lifetime context.Context, ref string, announceTimeout time.Duration, streamID uint32) error {
	return c.waitTTSResult(ctx, lifetime, ref, announceTimeout, streamID, true)
}

func (c *Coordinator) waitTTS(ctx, lifetime context.Context, ref string, announceTimeout time.Duration, streamID ...uint32) error {
	var id uint32
	if len(streamID) != 0 {
		id = streamID[0]
	}
	return c.waitTTSResult(ctx, lifetime, ref, announceTimeout, id, false)
}

// An announcement timeout applies only until Speak. Once it has arrived,
// the playback context and the reader progress watchdog bound the wait.
func (c *Coordinator) waitTTSResult(ctx, lifetime context.Context, ref string, announceTimeout time.Duration, id uint32, cancelOnContext bool) error {
	if ref == "" {
		return errors.New("alice: missing TTS request reference")
	}
	var disconnected <-chan struct{}
	if lifetime != nil {
		disconnected = lifetime.Done()
	}
	timer := time.NewTimer(announceTimeout)
	defer timer.Stop()
	for {
		c.mu.Lock()
		result, changed, closed := c.ttsResults[ttsKey{ref, id}], c.ttsChanged, c.closed
		if id == 0 {
			for key, candidate := range c.ttsResults {
				if key.ref == ref && (result == nil || candidate.order > result.order) {
					result = candidate
				}
			}
		}
		c.mu.Unlock()
		if closed {
			return context.Canceled
		}
		if lifetime != nil && lifetime.Err() != nil {
			return uniproxy.ErrDisconnected
		}
		if result != nil {
			select {
			case <-result.done:
				return result.err
			case <-ctx.Done():
				if cancelOnContext {
					c.cancelTTSResult(result)
				}
				return ctx.Err()
			case <-disconnected:
				return uniproxy.ErrDisconnected
			}
		}
		select {
		case <-changed:
		case <-timer.C:
			if cancelOnContext {
				c.abandonTTSWait(ref, id, lifetime)
			}
			return fmt.Errorf("%w: %w", errTTSAnnounceTimeout, context.DeadlineExceeded)
		case <-ctx.Done():
			if cancelOnContext {
				c.abandonTTSWait(ref, id, lifetime)
			}
			return ctx.Err()
		case <-disconnected:
			return uniproxy.ErrDisconnected
		}
	}
}
