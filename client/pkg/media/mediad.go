// Package media implements local media playback, independently of TTS playback.
package media

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hajimehoshi/go-mp3"
	"github.com/OpenYAS/yass/pkg/hal"

	"openquasar/client/adapters"
	"openquasar/client/pkg/yandexmusic"
	"openquasar/pkg/audiowav"
)

type PlayerState string

const (
	StateStopped PlayerState = "Stopped"
	StatePlaying PlayerState = "Playing"
	StatePaused  PlayerState = "Paused"
)

type RepeatMode string

const (
	RepeatOff RepeatMode = "off"
	RepeatOne RepeatMode = "one"
	RepeatAll RepeatMode = "all"
)

type TrackMetadata struct {
	URL         string `json:"url"`
	LocalPath   string `json:"local_path,omitempty"`
	Title       string `json:"title,omitempty"`
	Artist      string `json:"artist,omitempty"`
	Album       string `json:"album,omitempty"`
	Type        string `json:"type,omitempty"`
	Live        bool   `json:"live,omitempty"`
	DurationSec int    `json:"duration,omitempty"`
	PositionSec int    `json:"position,omitempty"`
	BookID      string `json:"book_id,omitempty"`
	Chapter     int    `json:"chapter,omitempty"`
}

func isLiveTrack(meta TrackMetadata) bool {
	return meta.Live || strings.EqualFold(meta.Type, "radio")
}

type playbackSession struct {
	cancel      context.CancelFunc
	done        chan struct{}
	httpClient  *http.Client
	playPCM     func(context.Context, io.Reader, int) error
	generation  uint64
	playedBytes int64
	skipBytes   int64
	isUserURL   bool
	liveFlag    atomic.Uint32
}

func (s *playbackSession) isLive() bool {
	return s.liveFlag.Load() != 0
}

type MediaPlayer struct {
	mu          sync.Mutex
	state       PlayerState
	current     TrackMetadata
	session     *playbackSession
	owner       context.Context
	generation  uint64
	pauseOffset int64
	onState     func(PlayerState, TrackMetadata)
	lg          *log.Logger
	// One reusable transport; tests inject an in-memory transport or httptest client.
	httpClient    *http.Client
	stream        adapters.AudioStreamAdapter
	playPCM       func(context.Context, io.Reader, int) error
	queue         []TrackMetadata
	queueIdx      int
	nextResolver  func(ctx context.Context, item TrackMetadata) (string, error)
	moreProvider  func(ctx context.Context) ([]TrackMetadata, error) // OQ-A35: авто-подгрузка треков («Моя волна»)
	onBeforePlay  func()
	onTrackStart  func(TrackMetadata)
	urlPolicy     URLPolicy
	localRoot     string
	localLibrary  localLibrary
	activeUserURL bool
	shuffle       bool
	repeatMode    RepeatMode
	rng           *rand.Rand
	suspendDepth  int
	suspendEpoch  uint64

	// OQ-A13: generation ID и отмена устаревших асинхронных резолверов при Next/Prev/Stop
	navGen    uint64
	navCancel context.CancelFunc
}

func (p *MediaPlayer) SetLocalMediaRoot(root string) {
	root = strings.TrimSpace(root)
	library := newLocalLibrary(root)
	p.mu.Lock()
	p.localRoot = root
	p.localLibrary = library
	p.mu.Unlock()
}

func (p *MediaPlayer) getLocalLibrary() localLibrary {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.localLibrary
}

func (p *MediaPlayer) LocalMediaRoot() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.localRoot
}

func (p *MediaPlayer) SetOnTrackStart(fn func(TrackMetadata)) {
	p.mu.Lock()
	p.onTrackStart = fn
	p.mu.Unlock()
}

func (p *MediaPlayer) SetShuffle(enabled bool) {
	p.mu.Lock()
	p.shuffle = enabled
	p.mu.Unlock()
}

func (p *MediaPlayer) Shuffle() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.shuffle
}

func (p *MediaPlayer) SetRepeatMode(mode RepeatMode) error {
	switch mode {
	case "", RepeatOff:
		mode = RepeatOff
	case RepeatOne, RepeatAll:
	default:
		return fmt.Errorf("unsupported repeat mode %q", mode)
	}
	p.mu.Lock()
	p.repeatMode = mode
	p.mu.Unlock()
	return nil
}

func (p *MediaPlayer) RepeatMode() RepeatMode {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.repeatMode == "" {
		return RepeatOff
	}
	return p.repeatMode
}

// PlayLocalFile validates relPath against LocalMediaRoot and starts local audio playback.
func (p *MediaPlayer) PlayLocalFile(ctx context.Context, relPath string, meta TrackMetadata) error {
	rel, _, err := ResolveSafeLocalFile(p.LocalMediaRoot(), relPath)
	if err != nil {
		return err
	}
	meta.LocalPath = rel
	meta.URL = localURLScheme + rel
	if meta.Title == "" {
		meta.Title = strings.TrimSuffix(filepath.Base(rel), filepath.Ext(rel))
	}
	if meta.Type == "" {
		meta.Type = "local"
	}
	p.mu.Lock()
	p.queue = []TrackMetadata{meta}
	p.queueIdx = 0
	p.nextResolver = nil
	p.mu.Unlock()
	return p.playURLInternalWithOffset(ctx, meta.URL, meta, nil, false, 0)
}

// SetOnBeforePlay registers a source-arbitration hook invoked outside the player lock
// right before MediaPlayer starts or resumes playback (e.g. pausing Spotify).
func (p *MediaPlayer) SetOnBeforePlay(fn func()) {
	p.mu.Lock()
	p.onBeforePlay = fn
	p.mu.Unlock()
}

// SetURLPolicy configures SSRF and host allowlist restrictions for PlayUserURL and saved radio stations.
func (p *MediaPlayer) SetURLPolicy(policy URLPolicy) {
	p.mu.Lock()
	policy.AllowedHosts = slices.Clone(policy.AllowedHosts)
	p.urlPolicy = policy
	p.mu.Unlock()
}

// URLPolicy returns a snapshot of the configured user URL network policy.
func (p *MediaPlayer) URLPolicy() URLPolicy {
	p.mu.Lock()
	defer p.mu.Unlock()
	pol := p.urlPolicy
	pol.AllowedHosts = slices.Clone(pol.AllowedHosts)
	return pol
}

// QueueSnapshot returns a copy of the current track queue and active index.
func (p *MediaPlayer) QueueSnapshot() ([]TrackMetadata, int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.queue), p.queueIdx
}

func NewMediaPlayer(_ adapters.AudioAdapter, stream adapters.AudioStreamAdapter, _ hal.LedController, lg *log.Logger) *MediaPlayer {
	if lg == nil {
		lg = log.Default()
	}
	p := &MediaPlayer{
		state:      StateStopped,
		lg:         lg,
		httpClient: yandexmusic.NewHTTPClient(0),
		stream:     stream,
		repeatMode: RepeatOff,
		rng:        rand.New(rand.NewSource(time.Now().UnixNano())),
	}
	p.playPCM = p.defaultPlayPCM
	return p
}
func (p *MediaPlayer) defaultPlayPCM(ctx context.Context, src io.Reader, rate int) error {
	if p.stream != nil {
		return p.stream.PlayReaderStream(ctx, src, fmt.Sprintf("audio/x-pcm;rate=%d;channels=2", rate))
	}
	_, err := io.Copy(io.Discard, src)
	return err
}
func (p *MediaPlayer) SetPlayPCM(fn func(context.Context, io.Reader, int) error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.playPCM = fn
}
func (p *MediaPlayer) SetHTTPClient(c *http.Client) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.httpClient = c
}
func (p *MediaPlayer) SetOnStateChange(cb func(PlayerState, TrackMetadata)) {
	p.mu.Lock()
	p.onState = cb
	p.mu.Unlock()
}
func (p *MediaPlayer) GetState() (PlayerState, TrackMetadata) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stateLocked()
}

func (p *MediaPlayer) stateLocked() (PlayerState, TrackMetadata) {
	meta := p.current
	if p.state == StatePlaying && p.session != nil && !isLiveTrack(meta) && !p.session.isLive() {
		pos := int((p.pauseOffset + atomic.LoadInt64(&p.session.playedBytes)) / (48000 * 4))
		if pos < 0 {
			pos = 0
		}
		if meta.DurationSec > 0 && pos > meta.DurationSec {
			pos = meta.DurationSec
		}
		meta.PositionSec = pos
	}
	return p.state, meta
}

func (p *MediaPlayer) urlPolicyLocked() URLPolicy {
	pol := p.urlPolicy
	pol.AllowedHosts = slices.Clone(pol.AllowedHosts)
	return pol
}

// startLocked atomically replaces a session. Only that exact session may clear
// the state when its worker exits. ctx owns both HTTP and the player process.
func (p *MediaPlayer) startLocked(ctx context.Context, url string, meta TrackMetadata) (*playbackSession, context.Context) {
	if p.session != nil {
		p.session.cancel()
	}
	p.generation++
	playCtx, cancel := context.WithCancel(ctx)
	live := isLiveTrack(meta)
	skip := int64(0)
	if !live {
		skip = p.pauseOffset
	} else {
		p.pauseOffset = 0
		meta.PositionSec = 0
		meta.Live = true
	}
	client := p.httpClient
	isUser := p.activeUserURL
	if isUser {
		client = NewSafeHTTPClient(p.urlPolicyLocked(), 0)
	}
	s := &playbackSession{
		cancel:     cancel,
		done:       make(chan struct{}),
		httpClient: client,
		playPCM:    p.playPCM,
		generation: p.generation,
		skipBytes:  skip,
		isUserURL:  isUser,
	}
	if live {
		s.liveFlag.Store(1)
	}
	meta.URL = url
	p.state, p.current, p.session, p.owner = StatePlaying, meta, s, ctx
	return s, playCtx
}
func (p *MediaPlayer) PlayURL(ctx context.Context, url string, meta TrackMetadata) error {
	return p.playURLInternal(ctx, url, meta, nil, false)
}

// PlayUserURL validates user-supplied HTTP(S) radio or stream URLs against URLPolicy
// (SSRF, redirect limits) before starting playback, and persists policy enforcement
// across playlist hops, Next/Prev, Resume, Suspend release, and live reconnects.
func (p *MediaPlayer) PlayUserURL(ctx context.Context, rawURL string, meta TrackMetadata) error {
	policy := p.URLPolicy()
	valCtx := ctx
	if valCtx == nil {
		valCtx = context.Background()
	}
	checkCtx, cancel := context.WithTimeout(valCtx, 5*time.Second)
	u, err := ValidateMediaURL(checkCtx, rawURL, policy)
	cancel()
	if err != nil {
		return err
	}
	return p.playURLInternal(valCtx, u.String(), meta, nil, true)
}

func (p *MediaPlayer) playURLInternal(ctx context.Context, url string, meta TrackMetadata, navigation *uint64, isUser bool) error {
	return p.playURLInternalWithOffset(ctx, url, meta, navigation, isUser, 0)
}

func (p *MediaPlayer) playURLInternalWithOffset(ctx context.Context, url string, meta TrackMetadata, navigation *uint64, isUser bool, startOffsetSec int) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if startOffsetSec < 0 {
		startOffsetSec = 0
	}
	if strings.HasPrefix(url, localURLScheme) {
		if isUser {
			return fmt.Errorf("unsupported media URL scheme %q", "local")
		}
		rel, _, err := ResolveSafeLocalFile(p.LocalMediaRoot(), url)
		if err != nil {
			return err
		}
		meta.LocalPath = rel
		url = localURLScheme + rel
	} else {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return err
		}
		if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
			return fmt.Errorf("unsupported media URL scheme %q", req.URL.Scheme)
		}
	}
	// If the caller supplied a context with a deadline (such as a short directive handler context),
	// detach the lifetime from that deadline so playback is not aborted when the handler returns.
	if _, hasDeadline := ctx.Deadline(); hasDeadline {
		ctx = context.WithoutCancel(ctx)
	}
	p.mu.Lock()
	if navigation != nil && p.navGen != *navigation {
		p.mu.Unlock()
		return context.Canceled
	}
	beforePlay := p.onBeforePlay
	p.mu.Unlock()
	if beforePlay != nil {
		beforePlay()
	}

	if isUser {
		policy := p.URLPolicy()
		checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		u, vErr := ValidateMediaURL(checkCtx, url, policy)
		cancel()
		if vErr != nil {
			return vErr
		}
		url = u.String()
	}

	p.mu.Lock()
	if navigation != nil && p.navGen != *navigation {
		p.mu.Unlock()
		return context.Canceled
	}
	if navigation == nil {
		p.navGen++
		if p.navCancel != nil {
			p.navCancel()
			p.navCancel = nil
		}
	}
	p.suspendDepth = 0
	p.suspendEpoch++
	p.activeUserURL = isUser
	if isLiveTrack(meta) {
		p.pauseOffset = 0
		meta.PositionSec = 0
	} else {
		p.pauseOffset = int64(startOffsetSec) * (48000 * 4)
		meta.PositionSec = startOffsetSec
	}
	s, playCtx := p.startLocked(ctx, url, meta)
	meta = p.current
	cb := p.onState
	trackCB := p.onTrackStart
	p.mu.Unlock()
	// The worker is scheduled before callbacks: a slow callback cannot prevent cancellation.
	go p.run(playCtx, s, url)
	if trackCB != nil {
		trackCB(meta)
	}
	if cb != nil {
		cb(StatePlaying, meta)
	}
	return nil
}
func (p *MediaPlayer) run(ctx context.Context, s *playbackSession, url string) {
	defer close(s.done)
	defer s.cancel()
	finishedNormally := false
	defer func() {
		p.mu.Lock()
		if p.session != s || p.generation != s.generation {
			p.mu.Unlock()
			return
		}
		p.session = nil
		p.state = StateStopped
		finishedTrack := p.current
		p.current = TrackMetadata{}
		cb := p.onState
		var nextItem TrackMetadata
		var nextOwner, nextCtx context.Context
		var curNav uint64
		hasMore := false
		if finishedNormally {
			if p.repeatMode == RepeatOne && finishedTrack.URL != "" {
				nextItem = finishedTrack
				nextItem.PositionSec = 0
				hasMore = true
			} else if nextIdx, ok := p.pickNextQueueIndexLocked(); ok &&
				(p.nextResolver != nil || len(p.queue) > 1 || p.repeatMode == RepeatAll) {
				p.queueIdx = nextIdx
				nextItem = p.queue[p.queueIdx]
				hasMore = true
			}
		}
		// OQ-A35: если пачка закончилась, но задан moreProvider («Моя волна»), подгружаем следующую пачку
		if !hasMore && finishedNormally && p.repeatMode != RepeatOne && p.moreProvider != nil {
			moreFn := p.moreProvider
			navGen := p.navGen
			moreCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
			if p.navCancel != nil {
				p.navCancel()
			}
			p.navCancel = cancel
			p.mu.Unlock()
			newItems, err := moreFn(moreCtx)
			cancel()
			p.mu.Lock()
			if p.navGen != navGen || p.generation != s.generation || ctx.Err() != nil {
				p.mu.Unlock()
				return
			}
			if err == nil && len(newItems) > 0 {
				p.queue = append(p.queue, newItems...)
				if nextIdx, ok := p.pickNextQueueIndexLocked(); ok {
					p.queueIdx = nextIdx
					nextItem = p.queue[p.queueIdx]
					hasMore = true
				}
			}
		}
		if hasMore {
			p.navGen++
			curNav = p.navGen
			if p.navCancel != nil {
				p.navCancel()
			}
			ownerCtx := p.owner
			if ownerCtx == nil {
				ownerCtx = context.Background()
			}
			navCtx, cancel := context.WithCancel(ownerCtx)
			p.navCancel = cancel
			nextCtx = navCtx
			nextOwner = ownerCtx
		}
		p.mu.Unlock()
		if hasMore && nextOwner != nil {
			go p.playQueueIndex(nextCtx, nextOwner, curNav, nextItem)
			return
		}
		if cb != nil {
			cb(StateStopped, TrackMetadata{})
		}
	}()
	const maxLiveReconnects = 2
	streamURL := url
	reconnects := 0
	if strings.HasPrefix(streamURL, localURLScheme) {
		p.runLocal(ctx, s, streamURL, &finishedNormally)
		return
	}
	for {
		var retryStream bool
		for hop := 0; hop < 2; hop++ {
			client := s.httpClient
			if s.isUserURL {
				pol := p.URLPolicy()
				valCtx, valCancel := context.WithTimeout(ctx, 5*time.Second)
				u, vErr := ValidateMediaURL(valCtx, streamURL, pol)
				valCancel()
				if vErr != nil {
					p.lg.Printf("[mediad] user URL blocked by network policy: %v", vErr)
					return
				}
				streamURL = u.String()
				client = NewSafeHTTPClient(pol, 0)
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, streamURL, nil)
			if err != nil {
				return
			}
			req.Header.Set("User-Agent", "OpenQuasar/1.0")
			resp, err := client.Do(req)
			if err != nil {
				if ctx.Err() == nil {
					p.lg.Printf("[mediad] fetch: %v", err)
					if s.isLive() && reconnects > 0 && reconnects <= maxLiveReconnects {
						retryStream = true
					}
				}
				break
			}

			stopWatch := make(chan struct{})
			go func(body io.Closer) {
				select {
				case <-ctx.Done():
					_ = body.Close()
				case <-stopWatch:
				}
			}(resp.Body)
			stopResp := sync.OnceFunc(func() {
				close(stopWatch)
				_ = resp.Body.Close()
			})

			if resp.StatusCode != http.StatusOK {
				stopResp()
				p.lg.Printf("[mediad] http status %d", resp.StatusCode)
				return
			}

			ct := strings.ToLower(resp.Header.Get("Content-Type"))
			finalURL := streamURL
			if resp.Request != nil && resp.Request.URL != nil {
				finalURL = resp.Request.URL.String()
			}
			icyName := strings.TrimSpace(resp.Header.Get("icy-name"))
			icyGenre := strings.TrimSpace(resp.Header.Get("icy-genre"))
			hasICY := icyName != "" || icyGenre != "" ||
				strings.TrimSpace(resp.Header.Get("icy-metaint")) != "" ||
				strings.TrimSpace(resp.Header.Get("icy-br")) != ""
			if hasICY {
				s.liveFlag.Store(1)
				p.mu.Lock()
				if p.session == s && p.generation == s.generation {
					changed := !p.current.Live
					p.current.Live = true
					if icyName != "" && p.current.Title == "" {
						p.current.Title = icyName
						changed = true
					}
					if icyGenre != "" && p.current.Album == "" {
						p.current.Album = icyGenre
						changed = true
					}
					updated, cb := p.current, p.onState
					p.mu.Unlock()
					if changed && cb != nil {
						cb(StatePlaying, updated)
					}
				} else {
					p.mu.Unlock()
				}
			}

			if isM3U, isPLS := isPlaylistResponse(finalURL, ct); isM3U || isPLS {
				rawPlaylist, readErr := io.ReadAll(io.LimitReader(resp.Body, maxPlaylistBytes+1))
				stopResp()
				if hop > 0 || readErr != nil || len(rawPlaylist) > maxPlaylistBytes {
					if readErr != nil && ctx.Err() == nil {
						p.lg.Printf("[mediad] playlist read: %v", readErr)
					}
					return
				}
				tracks, _ := ParsePlaylist(finalURL, ct, rawPlaylist)
				if len(tracks) == 0 {
					p.lg.Printf("[mediad] playlist contained no playable HTTP(S) entries")
					return
				}
				streamURL = tracks[0].URL
				s.liveFlag.Store(1)
				p.mu.Lock()
				if p.session == s && p.generation == s.generation {
					if len(tracks) > 1 {
						for idx := range tracks {
							if tracks[idx].Type == "" {
								tracks[idx].Type = "radio"
							}
							tracks[idx].Live = true
						}
						p.queue = tracks
						p.queueIdx = 0
						p.nextResolver = func(_ context.Context, item TrackMetadata) (string, error) {
							return item.URL, nil
						}
					}
					p.current.URL = streamURL
					p.current.Live = true
					if p.current.Title == "" && tracks[0].Title != "" {
						p.current.Title = tracks[0].Title
					}
					if p.current.Type == "" {
						p.current.Type = "radio"
					}
					updated, cb := p.current, p.onState
					p.mu.Unlock()
					if cb != nil {
						cb(StatePlaying, updated)
					}
				} else {
					p.mu.Unlock()
				}
				continue
			}

			var pcm io.Reader
			rate := 48000
			if strings.Contains(ct, "audio/wav") || strings.Contains(ct, "audio/x-wav") || strings.Contains(ct, "audio/wave") ||
				strings.HasSuffix(strings.ToLower(strings.Split(finalURL, "?")[0]), ".wav") {
				wavData, wavErr := io.ReadAll(io.LimitReader(resp.Body, audiowav.MaxBytes+1))
				stopResp()
				if wavErr != nil || len(wavData) > audiowav.MaxBytes {
					if wavErr != nil && ctx.Err() == nil {
						p.lg.Printf("[mediad] wav read: %v", wavErr)
					}
					return
				}
				fmtInfo, samples, parseErr := audiowav.PCM16(wavData)
				if parseErr != nil {
					p.lg.Printf("[mediad] wav decode: %v", parseErr)
					return
				}
				if fmtInfo.SampleRate > 0 && fmtInfo.Channels > 0 {
					if durSec := len(samples) / (fmtInfo.SampleRate * fmtInfo.Channels * 2); durSec > 0 {
						p.updateDuration(s, durSec)
					}
				}
				pcm = bytes.NewReader(samples)
				if fmtInfo.SampleRate != 48000 {
					pcm = NewChannelResampler(pcm, fmtInfo.SampleRate, 48000, fmtInfo.Channels)
				}
				if fmtInfo.Channels == 1 {
					pcm = &monoToStereoReader{src: pcm}
				}
			} else {
				dec, decErr := mp3.NewDecoder(resp.Body)
				if decErr != nil {
					stopResp()
					p.lg.Printf("[mediad] mp3 decode: %v", decErr)
					return
				}
				if decLen := dec.Length(); decLen > 0 && dec.SampleRate() > 0 {
					durSec := int(decLen / int64(dec.SampleRate()*4))
					if durSec > 0 {
						p.updateDuration(s, durSec)
					}
				}
				pcm = dec
				rate = dec.SampleRate()
				if rate != 48000 {
					pcm = NewResampler(pcm, rate, 48000)
					rate = 48000
				}
			}

			if !s.isLive() && s.skipBytes > 0 {
				skipPCMBytes(pcm, s.skipBytes)
			}
			beforePlayed := atomic.LoadInt64(&s.playedBytes)
			trackingReader := &offsetTrackingReader{
				r:      pcm,
				played: &s.playedBytes,
			}
			err = s.playPCM(ctx, trackingReader, rate)
			stopResp()
			if err != nil && ctx.Err() == nil {
				p.lg.Printf("[mediad] playback: %v", err)
				if s.isLive() && atomic.LoadInt64(&s.playedBytes) > beforePlayed && reconnects < maxLiveReconnects {
					retryStream = true
					break
				}
				return
			}
			if err == nil && ctx.Err() == nil {
				finishedNormally = true
			}
			return
		}
		if !retryStream || ctx.Err() != nil || reconnects >= maxLiveReconnects {
			return
		}
		reconnects++
		p.lg.Printf("[mediad] reconnecting live stream (attempt %d/%d)", reconnects, maxLiveReconnects)
		t := time.NewTimer(time.Duration(reconnects) * 200 * time.Millisecond)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}

func skipPCMBytes(pcm io.Reader, skipBytes int64) {
	if skipBytes <= 0 {
		return
	}
	skipBuf := make([]byte, 32768)
	rem := skipBytes
	for rem > 0 {
		toRead := int64(len(skipBuf))
		if rem < toRead {
			toRead = rem
		}
		n, err := pcm.Read(skipBuf[:toRead])
		if n > 0 {
			rem -= int64(n)
		}
		if err != nil {
			break
		}
	}
}

func (p *MediaPlayer) updateDuration(s *playbackSession, durSec int) {
	if durSec <= 0 {
		return
	}
	p.mu.Lock()
	if p.session != s || p.generation != s.generation || p.current.DurationSec > 0 {
		p.mu.Unlock()
		return
	}
	p.current.DurationSec = durSec
	updated, cb := p.current, p.onState
	p.mu.Unlock()
	if cb != nil {
		cb(StatePlaying, updated)
	}
}

func (p *MediaPlayer) runLocal(ctx context.Context, s *playbackSession, streamURL string, finishedNormally *bool) {
	rel, f, err := p.getLocalLibrary().open(streamURL, ".wav", ".mp3", ".pcm")
	if err != nil {
		p.lg.Printf("[mediad] blocked local file %q: %v", streamURL, err)
		return
	}
	defer f.Close()

	ext := strings.ToLower(filepath.Ext(rel))
	var pcm io.Reader
	rate := 48000
	switch ext {
	case ".wav":
		wavData, wavErr := io.ReadAll(io.LimitReader(f, audiowav.MaxBytes+1))
		if wavErr != nil || len(wavData) > audiowav.MaxBytes {
			p.lg.Printf("[mediad] local wav read error or oversize: %v", wavErr)
			return
		}
		fmtInfo, samples, parseErr := audiowav.PCM16(wavData)
		if parseErr != nil {
			p.lg.Printf("[mediad] local wav decode: %v", parseErr)
			return
		}
		if fmtInfo.SampleRate > 0 && fmtInfo.Channels > 0 {
			if durSec := len(samples) / (fmtInfo.SampleRate * fmtInfo.Channels * 2); durSec > 0 {
				p.updateDuration(s, durSec)
			}
		}
		pcm = bytes.NewReader(samples)
		if fmtInfo.SampleRate != 48000 {
			pcm = NewChannelResampler(pcm, fmtInfo.SampleRate, 48000, fmtInfo.Channels)
		}
		if fmtInfo.Channels == 1 {
			pcm = &monoToStereoReader{src: pcm}
		}
	case ".mp3":
		dec, decErr := mp3.NewDecoder(f)
		if decErr != nil {
			p.lg.Printf("[mediad] local mp3 decode: %v", decErr)
			return
		}
		if decLen := dec.Length(); decLen > 0 && dec.SampleRate() > 0 {
			if durSec := int(decLen / int64(dec.SampleRate()*4)); durSec > 0 {
				p.updateDuration(s, durSec)
			}
		}
		pcm = dec
		rate = dec.SampleRate()
		if rate != 48000 {
			pcm = NewResampler(pcm, rate, 48000)
			rate = 48000
		}
	case ".pcm":
		if info, statErr := f.Stat(); statErr == nil && info.Size() > 0 {
			if durSec := int(info.Size() / (48000 * 4)); durSec > 0 {
				p.updateDuration(s, durSec)
			}
		}
		pcm = f
	default:
		return
	}

	if s.skipBytes > 0 {
		skipPCMBytes(pcm, s.skipBytes)
	}
	trackingReader := &offsetTrackingReader{
		r:      pcm,
		played: &s.playedBytes,
	}
	playErr := s.playPCM(ctx, trackingReader, rate)
	if playErr != nil && ctx.Err() == nil {
		p.lg.Printf("[mediad] local playback: %v", playErr)
		return
	}
	if playErr == nil && ctx.Err() == nil {
		*finishedNormally = true
	}
}

func (p *MediaPlayer) pickNextQueueIndexLocked() (int, bool) {
	if len(p.queue) == 0 {
		return 0, false
	}
	if p.shuffle && len(p.queue) > 1 && p.rng != nil {
		idx := p.rng.Intn(len(p.queue) - 1)
		if idx >= p.queueIdx {
			idx++
		}
		return idx, true
	}
	if p.queueIdx+1 < len(p.queue) {
		return p.queueIdx + 1, true
	}
	if p.repeatMode == RepeatAll {
		return 0, true
	}
	return 0, false
}

// PlayQueue запускает воспроизведение очереди треков (радио/плейлист/альбом).
func (p *MediaPlayer) PlayQueue(ctx context.Context, queue []TrackMetadata, resolver func(ctx context.Context, item TrackMetadata) (string, error)) error {
	return p.PlayQueueFrom(ctx, queue, 0, 0, resolver)
}

// PlayQueueFrom starts playback from a specific queue item and offset (used by audiobooks and queue jump).
func (p *MediaPlayer) PlayQueueFrom(ctx context.Context, queue []TrackMetadata, startIdx, seekSec int, resolver func(ctx context.Context, item TrackMetadata) (string, error)) error {
	if len(queue) == 0 {
		return errors.New("empty track queue")
	}
	if startIdx < 0 || startIdx >= len(queue) {
		return fmt.Errorf("queue index %d out of range", startIdx)
	}
	p.mu.Lock()
	p.suspendDepth = 0
	p.suspendEpoch++
	p.activeUserURL = false
	p.queue = append([]TrackMetadata(nil), queue...)
	p.queueIdx = startIdx
	p.nextResolver = resolver
	p.navGen++
	if p.navCancel != nil {
		p.navCancel()
		p.navCancel = nil
	}
	first := p.queue[startIdx]
	gen := p.navGen
	p.mu.Unlock()

	directURL := first.URL
	if directURL == "" && first.LocalPath != "" {
		directURL = localURLScheme + first.LocalPath
	}
	isDirect := strings.HasPrefix(directURL, "http://") || strings.HasPrefix(directURL, "https://") || strings.HasPrefix(directURL, localURLScheme)
	if !isDirect && resolver != nil {
		u, err := resolver(ctx, first)
		if err != nil {
			return err
		}
		directURL = u
	}
	return p.playURLInternalWithOffset(ctx, directURL, first, &gen, false, seekSec)
}

func (p *MediaPlayer) Enqueue(items ...TrackMetadata) error {
	if len(items) == 0 {
		return errors.New("no tracks provided")
	}
	pol := p.URLPolicy()
	localRoot := p.LocalMediaRoot()
	clean := make([]TrackMetadata, 0, len(items))
	for _, it := range items {
		if it.LocalPath != "" || strings.HasPrefix(it.URL, localURLScheme) {
			raw := it.LocalPath
			if raw == "" {
				raw = it.URL
			}
			rel, _, err := ResolveSafeLocalFile(localRoot, raw)
			if err != nil {
				return err
			}
			it.LocalPath = rel
			it.URL = localURLScheme + rel
			if it.Type == "" {
				it.Type = "local"
			}
		} else if strings.TrimSpace(it.URL) != "" {
			if _, err := ValidateMediaURL(context.Background(), it.URL, pol); err != nil {
				return err
			}
		} else {
			return errors.New("queued track requires url or local_path")
		}
		clean = append(clean, it)
	}

	p.mu.Lock()
	wasEmpty := len(p.queue) == 0 && p.state == StateStopped
	p.queue = append(p.queue, clean...)
	if wasEmpty {
		p.queueIdx = 0
	}
	p.mu.Unlock()
	if wasEmpty {
		return p.PlayQueueFrom(context.Background(), clean, 0, 0, nil)
	}
	return nil
}

func (p *MediaPlayer) RemoveQueueItem(idx int) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if idx < 0 || idx >= len(p.queue) {
		return fmt.Errorf("queue index %d out of range", idx)
	}
	p.queue = append(p.queue[:idx], p.queue[idx+1:]...)
	if idx < p.queueIdx {
		p.queueIdx--
	} else if p.queueIdx >= len(p.queue) && len(p.queue) > 0 {
		p.queueIdx = len(p.queue) - 1
	}
	return nil
}

func (p *MediaPlayer) ClearQueue() {
	p.mu.Lock()
	p.queue = nil
	p.queueIdx = 0
	p.mu.Unlock()
}

func (p *MediaPlayer) PlayAt(ctx context.Context, idx int) error {
	p.mu.Lock()
	if idx < 0 || idx >= len(p.queue) {
		p.mu.Unlock()
		return fmt.Errorf("queue index %d out of range", idx)
	}
	p.queueIdx = idx
	item := p.queue[idx]
	resolver := p.nextResolver
	p.navGen++
	gen := p.navGen
	p.mu.Unlock()

	directURL := item.URL
	if directURL == "" && item.LocalPath != "" {
		directURL = localURLScheme + item.LocalPath
	}
	isDirect := strings.HasPrefix(directURL, "http://") || strings.HasPrefix(directURL, "https://") || strings.HasPrefix(directURL, localURLScheme)
	if !isDirect && resolver != nil {
		u, err := resolver(ctx, item)
		if err != nil {
			return err
		}
		directURL = u
	}
	return p.playURLInternalWithOffset(ctx, directURL, item, &gen, false, 0)
}

func (p *MediaPlayer) Seek(ctx context.Context, positionSec int) error {
	if ctx == nil {
		ctx = context.Background()
	}
	p.mu.Lock()
	if p.state == StateStopped {
		p.mu.Unlock()
		return errors.New("nothing is playing")
	}
	if isLiveTrack(p.current) || (p.session != nil && p.session.isLive()) {
		p.mu.Unlock()
		return errors.New("seek unsupported for live streams")
	}
	if positionSec < 0 {
		positionSec = 0
	}
	if p.current.DurationSec > 0 && positionSec > p.current.DurationSec {
		positionSec = p.current.DurationSec
	}
	if p.state == StatePaused {
		p.pauseOffset = int64(positionSec) * (48000 * 4)
		p.current.PositionSec = positionSec
		meta, cb := p.current, p.onState
		p.mu.Unlock()
		if cb != nil {
			cb(StatePaused, meta)
		}
		return nil
	}
	meta := p.current
	owner := p.owner
	if owner == nil {
		owner = ctx
	}
	isUser := p.activeUserURL
	curNav := p.navGen
	p.mu.Unlock()

	targetURL := meta.URL
	if targetURL == "" && meta.LocalPath != "" {
		targetURL = localURLScheme + meta.LocalPath
	}
	return p.playURLInternalWithOffset(owner, targetURL, meta, &curNav, isUser, positionSec)
}

func (p *MediaPlayer) playQueueIndex(ctx, owner context.Context, gen uint64, item TrackMetadata) {
	directURL := item.URL
	if directURL == "" && item.LocalPath != "" {
		directURL = localURLScheme + item.LocalPath
	}
	p.mu.Lock()
	if p.navGen != gen {
		p.mu.Unlock()
		return
	}
	resolver := p.nextResolver
	isUser := p.activeUserURL
	p.mu.Unlock()

	isDirect := strings.HasPrefix(directURL, "http://") || strings.HasPrefix(directURL, "https://") || strings.HasPrefix(directURL, localURLScheme)
	if !isDirect && resolver != nil {
		resCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		u, err := resolver(resCtx, item)
		cancel()
		if err != nil {
			if ctx.Err() == nil {
				p.lg.Printf("[mediad] resolve queue item error: %v", err)
			}
			return
		}
		directURL = u
	}

	if directURL != "" {
		if err := p.playURLInternal(owner, directURL, item, &gen, isUser); err != nil && ctx.Err() == nil {
			p.lg.Printf("[mediad] queue playback rejected: %v", err)
		}
	}
}

// SetMoreProvider задает функцию подгрузки следующих треков при приближении к концу очереди (OQ-A35).
func (p *MediaPlayer) SetMoreProvider(fn func(ctx context.Context) ([]TrackMetadata, error)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.moreProvider = fn
}

// Next переключает на следующий трек в очереди с отменой устаревших резолвов (OQ-A13)
// и автоматической подгрузкой следующей пачки, если очередь подошла к концу (OQ-A35).
func (p *MediaPlayer) Next() error {
	p.mu.Lock()
	hasDirectQueue := len(p.queue) > 1
	if p.nextResolver == nil && !hasDirectQueue {
		p.mu.Unlock()
		return adapters.ErrUnsupported
	}
	nextIdx, ok := p.pickNextQueueIndexLocked()
	if !ok && p.moreProvider == nil {
		p.mu.Unlock()
		return adapters.ErrUnsupported
	}
	p.suspendDepth = 0
	p.suspendEpoch++
	p.navGen++
	curNav := p.navGen
	if p.navCancel != nil {
		p.navCancel()
	}
	owner := p.owner
	if owner == nil {
		owner = context.Background()
	}
	navCtx, cancel := context.WithCancel(owner)
	p.navCancel = cancel
	if !ok && p.moreProvider != nil {
		moreFn := p.moreProvider
		p.mu.Unlock()
		moreCtx, cancelMore := context.WithTimeout(navCtx, 8*time.Second)
		newItems, err := moreFn(moreCtx)
		cancelMore()
		p.mu.Lock()
		if p.navGen != curNav || navCtx.Err() != nil {
			p.mu.Unlock()
			return context.Canceled
		}
		if err == nil && len(newItems) > 0 {
			p.queue = append(p.queue, newItems...)
		}
		nextIdx, ok = p.pickNextQueueIndexLocked()
	}
	if !ok {
		cancel()
		p.navCancel = nil
		p.mu.Unlock()
		return adapters.ErrUnsupported
	}
	p.queueIdx = nextIdx
	nextItem := p.queue[p.queueIdx]
	p.mu.Unlock()
	go p.playQueueIndex(navCtx, owner, curNav, nextItem)
	return nil
}

// Prev переключает на предыдущий трек в очереди с отменой устаревших резолвов (OQ-A13).
func (p *MediaPlayer) Prev() error {
	p.mu.Lock()
	hasDirectQueue := len(p.queue) > 1
	if p.nextResolver == nil && !hasDirectQueue {
		p.mu.Unlock()
		return adapters.ErrUnsupported
	}
	if p.queueIdx <= 0 {
		if p.repeatMode == RepeatAll && len(p.queue) > 1 {
			p.queueIdx = len(p.queue) - 1
		} else {
			p.mu.Unlock()
			return adapters.ErrUnsupported
		}
	} else {
		p.queueIdx--
	}
	prevItem := p.queue[p.queueIdx]
	p.suspendDepth = 0
	p.suspendEpoch++
	p.navGen++
	curNav := p.navGen
	if p.navCancel != nil {
		p.navCancel()
	}
	owner := p.owner
	if owner == nil {
		owner = context.Background()
	}
	navCtx, cancel := context.WithCancel(owner)
	p.navCancel = cancel
	p.mu.Unlock()

	go p.playQueueIndex(navCtx, owner, curNav, prevItem)
	return nil
}
func (p *MediaPlayer) pauseLocked() {
	if p.session != nil {
		if isLiveTrack(p.current) || p.session.isLive() {
			p.pauseOffset = 0
			p.current.PositionSec = 0
		} else {
			p.pauseOffset += atomic.LoadInt64(&p.session.playedBytes)
			p.current.PositionSec = int(p.pauseOffset / (48000 * 4))
		}
		p.session.cancel()
		p.session = nil
	}
	if p.navCancel != nil {
		p.navCancel()
		p.navCancel = nil
	}
	p.navGen++
	if p.stream != nil {
		_ = p.stream.StopPlayback()
	}
	p.generation++
	p.state = StatePaused
}
func (p *MediaPlayer) Pause() error {
	p.pause("")
	return nil
}

func (p *MediaPlayer) pause(bookID string) (TrackMetadata, bool) {
	p.mu.Lock()
	if bookID != "" && (p.current.Type != "audiobook" || p.current.BookID != bookID) {
		p.mu.Unlock()
		return TrackMetadata{}, false
	}
	p.suspendDepth = 0
	p.suspendEpoch++
	if p.state != StatePlaying {
		meta := p.current
		if p.state == StatePaused {
			// An explicit pause supersedes a temporary assistant suspension.
			p.generation++
		}
		p.mu.Unlock()
		return meta, meta.BookID != ""
	}
	p.pauseLocked()
	cb, meta := p.onState, p.current
	p.mu.Unlock()
	if cb != nil {
		cb(StatePaused, meta)
	}
	return meta, true
}
func (p *MediaPlayer) Resume() error {
	p.mu.Lock()
	p.suspendDepth = 0
	p.suspendEpoch++
	if p.state != StatePaused {
		p.mu.Unlock()
		return nil
	}
	if p.owner == nil {
		p.mu.Unlock()
		return context.Canceled
	}
	if err := p.owner.Err(); err != nil {
		p.mu.Unlock()
		return err
	}
	beforePlay := p.onBeforePlay
	isUser := p.activeUserURL
	rawURL := p.current.URL
	p.mu.Unlock()
	if beforePlay != nil {
		beforePlay()
	}
	if isUser {
		pol := p.URLPolicy()
		checkCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, err := ValidateMediaURL(checkCtx, rawURL, pol)
		cancel()
		if err != nil {
			return err
		}
	}
	p.mu.Lock()
	if p.state != StatePaused {
		p.mu.Unlock()
		return nil
	}
	if err := p.owner.Err(); err != nil {
		p.mu.Unlock()
		return err
	}
	meta := p.current
	s, ctx := p.startLocked(p.owner, meta.URL, meta)
	cb := p.onState
	p.mu.Unlock()
	go p.run(ctx, s, meta.URL)
	if cb != nil {
		cb(StatePlaying, meta)
	}
	return nil
}
func (p *MediaPlayer) Stop() error {
	p.stop(false)
	return nil
}

// StopIfActive stops playback, including a track held by Audio Focus.
// A user-paused track stays paused so another active source can handle Stop.
func (p *MediaPlayer) StopIfActive() bool {
	return p.stop(true)
}

func (p *MediaPlayer) stop(onlyActive bool) bool {
	p.mu.Lock()
	if onlyActive && p.state != StatePlaying && p.suspendDepth == 0 {
		p.mu.Unlock()
		return false
	}
	changed := p.state != StateStopped
	p.suspendDepth = 0
	p.suspendEpoch++
	if p.session != nil {
		p.session.cancel()
		p.session = nil
	}
	if p.navCancel != nil {
		p.navCancel()
		p.navCancel = nil
	}
	p.navGen++
	p.pauseOffset = 0
	if p.stream != nil {
		_ = p.stream.StopPlayback()
	}
	p.generation++
	p.state = StateStopped
	p.current = TrackMetadata{}
	cb := p.onState
	p.mu.Unlock()
	if changed && cb != nil {
		cb(StateStopped, TrackMetadata{})
	}
	return changed
}

// Suspend pauses music for an assistant or alarm audio focus hold, supporting
// nested calls (e.g. Voice -> Alarm -> Alarm ends while Voice continues).
// Releasing never overrides an explicit user Stop/Pause/Play* and always
// preserves user URL SSRF policy as well as live radio edge resume.
func (p *MediaPlayer) Suspend() func() {
	p.mu.Lock()
	if p.state == StatePlaying {
		p.pauseLocked()
		p.suspendDepth = 1
		p.suspendEpoch++
		epoch := p.suspendEpoch
		cb, meta := p.onState, p.current
		p.mu.Unlock()
		if cb != nil {
			cb(StatePaused, meta)
		}
		return sync.OnceFunc(func() { p.releaseSuspend(epoch) })
	}
	if p.state == StatePaused && p.suspendDepth > 0 {
		p.suspendDepth++
		epoch := p.suspendEpoch
		p.mu.Unlock()
		return sync.OnceFunc(func() { p.releaseSuspend(epoch) })
	}
	p.mu.Unlock()
	return func() {}
}

func (p *MediaPlayer) releaseSuspend(epoch uint64) {
	p.mu.Lock()
	if p.suspendEpoch != epoch || p.suspendDepth <= 0 {
		p.mu.Unlock()
		return
	}
	p.suspendDepth--
	if p.suspendDepth > 0 {
		p.mu.Unlock()
		return
	}
	if p.state != StatePaused || p.owner == nil || p.owner.Err() != nil {
		p.mu.Unlock()
		return
	}
	beforePlay := p.onBeforePlay
	isUser := p.activeUserURL
	rawURL := p.current.URL
	p.mu.Unlock()

	if beforePlay != nil {
		beforePlay()
	}
	if isUser {
		pol := p.URLPolicy()
		checkCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, err := ValidateMediaURL(checkCtx, rawURL, pol)
		cancel()
		if err != nil {
			p.lg.Printf("[mediad] suspend resume blocked by URLPolicy: %v", err)
			return
		}
	}

	p.mu.Lock()
	if p.suspendEpoch != epoch || p.state != StatePaused || p.owner == nil || p.owner.Err() != nil {
		p.mu.Unlock()
		return
	}
	meta := p.current
	s, ctx := p.startLocked(p.owner, meta.URL, meta)
	cb := p.onState
	p.mu.Unlock()
	go p.run(ctx, s, meta.URL)
	if cb != nil {
		cb(StatePlaying, meta)
	}
}

type offsetTrackingReader struct {
	r      io.Reader
	played *int64
}

func (tr *offsetTrackingReader) Read(p []byte) (int, error) {
	n, err := tr.r.Read(p)
	if n > 0 && tr.played != nil {
		atomic.AddInt64(tr.played, int64(n))
	}
	return n, err
}

type monoToStereoReader struct {
	src     io.Reader
	buf     []byte
	carry   byte
	hasByte bool
}

func (r *monoToStereoReader) Read(p []byte) (int, error) {
	if len(p) < 4 {
		return 0, io.ErrShortBuffer
	}
	monoBytes := (len(p) / 4) * 2
	if r.hasByte {
		monoBytes--
	}
	if monoBytes < 1 {
		monoBytes = 1
	}
	if cap(r.buf) < monoBytes+1 {
		r.buf = make([]byte, monoBytes+1)
	}
	offset := 0
	if r.hasByte {
		r.buf[0] = r.carry
		r.hasByte = false
		offset = 1
	}
	n, err := r.src.Read(r.buf[offset : offset+monoBytes])
	total := offset + n
	if total%2 == 1 {
		r.carry = r.buf[total-1]
		r.hasByte = true
		total--
	}
	frames := total / 2
	for i := 0; i < frames; i++ {
		lo, hi := r.buf[i*2], r.buf[i*2+1]
		dst := i * 4
		p[dst], p[dst+1], p[dst+2], p[dst+3] = lo, hi, lo, hi
	}
	return frames * 4, err
}
