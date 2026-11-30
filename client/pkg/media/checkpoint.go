package media

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
)

const maxCheckpointPositionSec = 24 * 60 * 60

type localQueueCheckpoint struct {
	Tracks      []TrackMetadata `json:"tracks"`
	Index       int             `json:"index"`
	PositionSec int             `json:"position_sec"`
}

func (p *MediaPlayer) localCheckpoint() (localQueueCheckpoint, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.queue) == 0 || len(p.queue) > maxLocalPlaylistEntries || p.queueIdx < 0 || p.queueIdx >= len(p.queue) {
		return localQueueCheckpoint{}, errors.New("local queue must contain 1..100 tracks with a selected track")
	}
	snapshot := localQueueCheckpoint{Index: p.queueIdx, Tracks: make([]TrackMetadata, 0, len(p.queue))}
	for _, item := range p.queue {
		if !filepath.IsLocal(filepath.FromSlash(item.LocalPath)) ||
			item.URL != localURLScheme+item.LocalPath || item.Type != "local" {
			return localQueueCheckpoint{}, errors.New("only local music can be saved in this queue")
		}
		snapshot.Tracks = append(snapshot.Tracks, TrackMetadata{
			LocalPath: item.LocalPath, Type: "local", Title: item.Title, Artist: item.Artist, Album: item.Album,
		})
	}
	state, current := p.stateLocked()
	if state != StateStopped {
		if current.Type != "local" || current.LocalPath != snapshot.Tracks[p.queueIdx].LocalPath {
			return localQueueCheckpoint{}, errors.New("active track does not match the selected local track")
		}
		snapshot.PositionSec = current.PositionSec
	}
	if snapshot.PositionSec < 0 || snapshot.PositionSec > maxCheckpointPositionSec {
		return localQueueCheckpoint{}, errors.New("position is outside the local queue checkpoint range")
	}
	return snapshot, nil
}

func (p *Plugin) restoreLocalQueue(ctx context.Context) error {
	if p.localQueuePath == "" {
		return errors.New("local queue persistence is disabled")
	}
	raw, err := readFileSmall(p.localQueuePath)
	if err != nil {
		return fmt.Errorf("read saved local queue: %w", err)
	}
	var snapshot localQueueCheckpoint
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		return fmt.Errorf("invalid saved local queue: %w", err)
	}
	if len(snapshot.Tracks) == 0 || len(snapshot.Tracks) > maxLocalPlaylistEntries ||
		snapshot.Index < 0 || snapshot.Index >= len(snapshot.Tracks) ||
		snapshot.PositionSec < 0 || snapshot.PositionSec > maxCheckpointPositionSec {
		return errors.New("invalid saved local queue")
	}
	library := p.player.getLocalLibrary()
	for i, track := range snapshot.Tracks {
		if !filepath.IsLocal(filepath.FromSlash(track.LocalPath)) {
			return fmt.Errorf("saved track %d is not a relative file", i+1)
		}
		rel, file, err := library.open(track.LocalPath, ".wav", ".mp3", ".pcm")
		if err != nil {
			return fmt.Errorf("saved track %d: %w", i+1, err)
		}
		_ = file.Close()
		snapshot.Tracks[i] = TrackMetadata{
			LocalPath: rel, URL: localURLScheme + rel, Type: "local", Title: track.Title, Artist: track.Artist, Album: track.Album,
		}
	}
	return p.player.PlayQueueFrom(p.playbackContext(ctx), snapshot.Tracks, snapshot.Index, snapshot.PositionSec, nil)
}
