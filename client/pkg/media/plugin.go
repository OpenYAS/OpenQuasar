package media

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"openquasar/sdk/plugin"
)

// Plugin exposes MediaPlayer stream URL, queue, local audio, favorites/history,
// internet radio stations, and audiobooks through OpenQuasar's plugin/Wire command router.
type Plugin struct {
	player         *MediaPlayer
	stations       *StationStore
	favorites      *FavoritesStore
	history        *HistoryStore
	audiobooks     *AudiobookController
	localQueuePath string

	mu            sync.RWMutex
	lifecycleCtx  context.Context
	lastStationID string
}

var (
	_ plugin.Plugin       = (*Plugin)(nil)
	_ plugin.Configurable = (*Plugin)(nil)
)

func NewPlugin(player *MediaPlayer, stationsPath string) *Plugin {
	dataDir := ""
	if stationsPath != "" {
		dataDir = filepath.Dir(stationsPath)
	}
	joinOrEmpty := func(name string) string {
		if dataDir == "" {
			return ""
		}
		return filepath.Join(dataDir, name)
	}
	fav := NewFavoritesStore(joinOrEmpty("media_favorites.json"))
	hist := NewHistoryStore(joinOrEmpty("media_history.json"))
	abStore := NewAudiobookStore(joinOrEmpty("audiobooks.json"))
	abCtrl := NewAudiobookController(player, abStore)

	return &Plugin{
		player:         player,
		stations:       NewStationStore(stationsPath),
		favorites:      fav,
		history:        hist,
		audiobooks:     abCtrl,
		localQueuePath: joinOrEmpty("media_local_queue.json"),
	}
}

func (p *Plugin) ID() string      { return "media" }
func (p *Plugin) Name() string    { return "OpenQuasar Media & Radio" }
func (p *Plugin) Version() string { return "1.1.0" }

func (p *Plugin) Stations() *StationStore          { return p.stations }
func (p *Plugin) Favorites() *FavoritesStore       { return p.favorites }
func (p *Plugin) History() *HistoryStore           { return p.history }
func (p *Plugin) Audiobooks() *AudiobookController { return p.audiobooks }

func (p *Plugin) setLifecycleContext(ctx context.Context) {
	p.mu.Lock()
	p.lifecycleCtx = ctx
	p.mu.Unlock()
}

func (p *Plugin) playbackContext(cmdCtx context.Context) context.Context {
	p.mu.RLock()
	ctx := p.lifecycleCtx
	p.mu.RUnlock()
	if ctx != nil {
		return ctx
	}
	if cmdCtx != nil {
		return context.WithoutCancel(cmdCtx)
	}
	return context.Background()
}

func (p *Plugin) playUserURL(ctx context.Context, rawURL string, meta TrackMetadata) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	_, err := ValidateMediaURL(checkCtx, rawURL, p.player.URLPolicy())
	cancel()
	if err != nil {
		return err
	}
	return p.player.PlayUserURL(p.playbackContext(ctx), rawURL, meta)
}

// PlayRadioByName implements voice radio lookup cleanly without extra dependencies.
func (p *Plugin) PlayRadioByName(ctx context.Context, query string) (string, error) {
	if p.player == nil || p.stations == nil {
		return "", errors.New("media plugin unavailable")
	}
	st, ok := p.stations.FindByName(query)
	if !ok {
		if strings.TrimSpace(query) == "" {
			return "", errors.New("no saved radio stations")
		}
		return "", fmt.Errorf("radio station %q not found", query)
	}
	if err := p.playUserURL(ctx, st.URL, TrackMetadata{Title: st.Name, Type: "radio", Live: true}); err != nil {
		return "", err
	}
	p.mu.Lock()
	p.lastStationID = st.ID
	p.mu.Unlock()
	return st.Name, nil
}

// ListRadioStations returns names of saved internet radio stations in order.
func (p *Plugin) ListRadioStations() []string {
	if p.stations == nil {
		return nil
	}
	list := p.stations.List()
	names := make([]string, 0, len(list))
	for _, st := range list {
		names = append(names, st.Name)
	}
	return names
}

// NextRadioStation switches playback to the next saved radio station.
func (p *Plugin) NextRadioStation(ctx context.Context) (string, error) {
	if p.player == nil || p.stations == nil {
		return "", errors.New("media plugin unavailable")
	}
	list := p.stations.List()
	if len(list) == 0 {
		return "", errors.New("no saved radio stations")
	}
	p.mu.RLock()
	lastID := p.lastStationID
	p.mu.RUnlock()
	nextIdx := 0
	for i, st := range list {
		if st.ID == lastID {
			nextIdx = (i + 1) % len(list)
			break
		}
	}
	chosen := list[nextIdx]
	if err := p.playUserURL(ctx, chosen.URL, TrackMetadata{Title: chosen.Name, Type: "radio", Live: true}); err != nil {
		return "", err
	}
	p.mu.Lock()
	p.lastStationID = chosen.ID
	p.mu.Unlock()
	return chosen.Name, nil
}

// HandleVoiceMediaCommand handles queue, shuffle, repeat, seek, favorites, history,
// and audiobook voice commands for Coordinator without duplicating media state.
func (p *Plugin) HandleVoiceMediaCommand(ctx context.Context, normalized string) (string, bool) {
	if p.player == nil {
		return "", false
	}
	switch normalized {
	case "перемешай треки", "включи перемешивание", "перемешать очередь":
		p.player.SetShuffle(true)
		return "Перемешивание включено", true
	case "выключи перемешивание", "отключи перемешивание", "по порядку":
		p.player.SetShuffle(false)
		return "Перемешивание выключено", true
	case "повтор трека", "включи повтор трека", "повторяй этот трек":
		_ = p.player.SetRepeatMode(RepeatOne)
		return "Повтор текущего трека включён", true
	case "включи повтор", "повтор очереди", "повторяй все":
		_ = p.player.SetRepeatMode(RepeatAll)
		return "Повтор всей очереди включён", true
	case "выключи повтор", "отключи повтор":
		_ = p.player.SetRepeatMode(RepeatOff)
		return "Повтор выключен", true
	case "добавь в избранное", "добавь трек в избранное", "мне нравится":
		st, meta := p.player.GetState()
		if st == StateStopped || (meta.URL == "" && meta.LocalPath == "") {
			return "Сейчас ничего не играет", true
		}
		added, err := p.favorites.Add(meta)
		if err != nil {
			return "Не удалось добавить в избранное", true
		}
		if !added {
			return "Этот трек уже в избранном", true
		}
		return "Трек добавлен в избранное", true
	case "что в избранном", "избранные треки", "список избранного":
		favs := p.favorites.List()
		if len(favs) == 0 {
			return "Список избранного пуст", true
		}
		var names []string
		for i, f := range favs {
			if i >= 5 {
				break
			}
			t := f.Title
			if t == "" {
				t = f.URL
			}
			names = append(names, t)
		}
		return "Избранное: " + strings.Join(names, ", "), true
	case "история треков", "история воспроизведения", "что я слушал":
		entries := p.history.List()
		if len(entries) == 0 {
			return "История воспроизведения пока пуста", true
		}
		var names []string
		for i, e := range entries {
			if i >= 5 {
				break
			}
			t := e.Track.Title
			if t == "" {
				t = e.Track.URL
			}
			names = append(names, t)
		}
		return "Недавние треки: " + strings.Join(names, ", "), true
	case "какие аудиокниги", "список аудиокниг", "мои аудиокниги":
		books := p.audiobooks.Store().ListBooks()
		if len(books) == 0 {
			return "В библиотеке пока нет аудиокниг", true
		}
		var names []string
		for _, b := range books {
			names = append(names, b.Title)
		}
		return "Доступные аудиокниги: " + strings.Join(names, ", "), true
	case "продолжи аудиокнигу", "включи последнюю аудиокнигу", "читай дальше":
		book, ch, pos, err := p.audiobooks.PlayBook(p.playbackContext(ctx), "", true)
		if err != nil {
			return err.Error(), true
		}
		return fmt.Sprintf("Продолжаю книгу «%s», глава %d с %d секунды", book.Title, ch+1, pos), true
	case "следующая глава", "следующая глава книги":
		if err := p.audiobooks.NextChapter(); err != nil {
			return "Следующей главы нет", true
		}
		return "Следующая глава", true
	case "предыдущая глава", "предыдущая глава книги":
		if err := p.audiobooks.PrevChapter(); err != nil {
			return "Предыдущей главы нет", true
		}
		return "Предыдущая глава", true
	case "поставь закладку", "добавь закладку", "сделай закладку":
		bm, err := p.audiobooks.AddCurrentBookmark("")
		if err != nil {
			return err.Error(), true
		}
		return fmt.Sprintf("Закладка поставлена: глава %d, %d секунда", bm.ChapterIdx+1, bm.PositionSec), true
	case "отмени таймер сна", "выключи таймер сна":
		if !p.audiobooks.CancelSleepTimer() {
			return "Таймер сна не установлен", true
		}
		return "Таймер сна отменён", true
	}

	if strings.HasPrefix(normalized, "включи аудиокнигу ") {
		query := strings.TrimSpace(strings.TrimPrefix(normalized, "включи аудиокнигу "))
		book, ch, pos, err := p.audiobooks.PlayBook(p.playbackContext(ctx), query, true)
		if err != nil {
			return err.Error(), true
		}
		return fmt.Sprintf("Включаю книгу «%s», глава %d с %d секунды", book.Title, ch+1, pos), true
	}

	if strings.HasPrefix(normalized, "таймер сна на ") {
		rest := strings.TrimSpace(strings.TrimPrefix(normalized, "таймер сна на "))
		fields := strings.Fields(rest)
		if len(fields) >= 1 {
			if mins, err := strconv.Atoi(fields[0]); err == nil && mins > 0 {
				if len(fields) > 1 && strings.HasPrefix(fields[1], "час") {
					mins *= 60
				}
				if _, err := p.audiobooks.SetSleepTimer(mins); err != nil {
					return err.Error(), true
				}
				return fmt.Sprintf("Таймер сна установлен на %d мин", mins), true
			}
		}
	}

	if strings.HasPrefix(normalized, "перемотай на ") {
		rest := strings.TrimSpace(strings.TrimPrefix(normalized, "перемотай на "))
		fields := strings.Fields(rest)
		if len(fields) >= 1 {
			if val, err := strconv.Atoi(fields[0]); err == nil && val >= 0 {
				sec := val
				if len(fields) > 1 && strings.HasPrefix(fields[1], "мин") {
					sec *= 60
				}
				if err := p.player.Seek(p.playbackContext(ctx), sec); err != nil {
					return "Не удалось перемотать: " + err.Error(), true
				}
				return fmt.Sprintf("Перемотала на %d секунд", sec), true
			}
		}
	}
	return "", false
}

func (p *Plugin) Init(ctx context.Context, env plugin.Environment) error {
	if p.player == nil {
		return errors.New("media plugin: player is nil")
	}
	p.setLifecycleContext(ctx)
	p.player.SetOnTrackStart(func(meta TrackMetadata) {
		_ = p.history.Record(meta)
		if meta.Type == "audiobook" && meta.BookID != "" {
			_ = p.audiobooks.Store().SaveProgress(BookProgress{
				BookID:      meta.BookID,
				ChapterIdx:  meta.Chapter,
				PositionSec: meta.PositionSec,
			})
		}
	})

	env.RegisterCommand("media.status", func(_ context.Context, _ json.RawMessage) (json.RawMessage, error) {
		st, meta := p.player.GetState()
		queue, qIdx := p.player.QueueSnapshot()
		var savedQueue, canSaveQueue bool
		if p.localQueuePath != "" && p.player.LocalMediaRoot() != "" {
			if info, err := os.Stat(p.localQueuePath); err == nil {
				savedQueue = info.Mode().IsRegular()
			}
			_, err := p.player.localCheckpoint()
			canSaveQueue = err == nil
		}
		return json.Marshal(map[string]any{
			"state":                st,
			"track":                meta,
			"queue_len":            len(queue),
			"queue_index":          qIdx,
			"queue":                queue,
			"shuffle":              p.player.Shuffle(),
			"repeat":               p.player.RepeatMode(),
			"local_media_root":     p.player.LocalMediaRoot(),
			"local_queue_saved":    savedQueue,
			"local_queue_can_save": canSaveQueue,
			"stations":             p.stations.List(),
			"favorites_count":      len(p.favorites.List()),
			"history_count":        len(p.history.List()),
		})
	})

	env.RegisterCommand("media.play_url", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req struct {
			URL    string `json:"url"`
			Title  string `json:"title,omitempty"`
			Artist string `json:"artist,omitempty"`
		}
		if err := json.Unmarshal(params, &req); err != nil || strings.TrimSpace(req.URL) == "" {
			return nil, errors.New("media.play_url requires url")
		}
		meta := TrackMetadata{URL: req.URL, Title: strings.TrimSpace(req.Title), Artist: strings.TrimSpace(req.Artist), Type: "stream"}
		if err := p.playUserURL(ctx, req.URL, meta); err != nil {
			return nil, err
		}
		st, cur := p.player.GetState()
		return json.Marshal(map[string]any{"state": st, "track": cur})
	})

	env.RegisterCommand("media.play_station", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req struct {
			ID   string `json:"id,omitempty"`
			Name string `json:"name,omitempty"`
		}
		if err := json.Unmarshal(params, &req); err != nil || (strings.TrimSpace(req.ID) == "" && strings.TrimSpace(req.Name) == "") {
			return nil, errors.New("media.play_station requires id or name")
		}
		var st RadioStation
		var ok bool
		if req.ID != "" {
			st, ok = p.stations.Get(strings.TrimSpace(req.ID))
		} else {
			st, ok = p.stations.FindByName(req.Name)
		}
		if !ok {
			return nil, errors.New("radio station not found")
		}
		if err := p.playUserURL(ctx, st.URL, TrackMetadata{Title: st.Name, Type: "radio", Live: true}); err != nil {
			return nil, err
		}
		return json.Marshal(st)
	})

	env.RegisterCommand("media.stations", func(_ context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req struct {
			Action string `json:"action"`
			ID     string `json:"id,omitempty"`
			Name   string `json:"name,omitempty"`
			URL    string `json:"url,omitempty"`
		}
		if len(params) > 0 {
			if err := json.Unmarshal(params, &req); err != nil {
				return nil, fmt.Errorf("media.stations invalid json: %w", err)
			}
		}
		switch req.Action {
		case "", "list":
			return json.Marshal(map[string]any{"stations": p.stations.List()})
		case "add":
			added, err := p.stations.Add(strings.TrimSpace(req.ID), req.Name, req.URL, p.player.URLPolicy())
			if err != nil {
				return nil, err
			}
			return json.Marshal(map[string]any{"station": added, "stations": p.stations.List()})
		case "remove":
			removed, err := p.stations.Remove(strings.TrimSpace(req.ID))
			if err != nil {
				return nil, err
			}
			return json.Marshal(map[string]any{"removed": removed, "stations": p.stations.List()})
		default:
			return nil, fmt.Errorf("unknown media.stations action %q", req.Action)
		}
	})

	env.RegisterCommand("media.seek", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req struct {
			PositionSec int `json:"position_sec"`
		}
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, err
		}
		if err := p.player.Seek(p.playbackContext(ctx), req.PositionSec); err != nil {
			return nil, err
		}
		st, cur := p.player.GetState()
		return json.Marshal(map[string]any{"state": st, "track": cur})
	})

	env.RegisterCommand("media.shuffle", func(_ context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req struct {
			Enabled *bool `json:"enabled"`
		}
		if len(params) > 0 {
			if err := json.Unmarshal(params, &req); err != nil {
				return nil, err
			}
		}
		next := !p.player.Shuffle()
		if req.Enabled != nil {
			next = *req.Enabled
		}
		p.player.SetShuffle(next)
		return json.Marshal(map[string]any{"shuffle": p.player.Shuffle()})
	})

	env.RegisterCommand("media.repeat", func(_ context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req struct {
			Mode RepeatMode `json:"mode"`
		}
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, err
		}
		if err := p.player.SetRepeatMode(req.Mode); err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{"repeat": p.player.RepeatMode()})
	})

	env.RegisterCommand("media.queue", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req struct {
			Action string          `json:"action"`
			Tracks []TrackMetadata `json:"tracks,omitempty"`
			Index  int             `json:"index,omitempty"`
		}
		if len(params) > 0 {
			if err := json.Unmarshal(params, &req); err != nil {
				return nil, err
			}
		}
		switch req.Action {
		case "", "list":
			q, idx := p.player.QueueSnapshot()
			return json.Marshal(map[string]any{"queue": q, "index": idx})
		case "enqueue":
			if err := p.player.Enqueue(req.Tracks...); err != nil {
				return nil, err
			}
		case "remove":
			if err := p.player.RemoveQueueItem(req.Index); err != nil {
				return nil, err
			}
		case "clear":
			p.player.ClearQueue()
		case "play_index":
			if err := p.player.PlayAt(p.playbackContext(ctx), req.Index); err != nil {
				return nil, err
			}
		case "save_local":
			if p.localQueuePath == "" {
				return nil, errors.New("local queue persistence is disabled")
			}
			snapshot, err := p.player.localCheckpoint()
			if err != nil {
				return nil, err
			}
			if err := writeJSONAtomic(p.localQueuePath, snapshot); err != nil {
				return nil, err
			}
		case "resume_local":
			if err := p.restoreLocalQueue(ctx); err != nil {
				return nil, err
			}
		default:
			return nil, fmt.Errorf("unknown media.queue action %q", req.Action)
		}
		q, idx := p.player.QueueSnapshot()
		return json.Marshal(map[string]any{"queue": q, "index": idx})
	})

	env.RegisterCommand("media.favorites", func(_ context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req struct {
			Action string         `json:"action"`
			Track  *TrackMetadata `json:"track,omitempty"`
			Key    string         `json:"key,omitempty"`
		}
		if len(params) > 0 {
			if err := json.Unmarshal(params, &req); err != nil {
				return nil, err
			}
		}
		switch req.Action {
		case "", "list":
			return json.Marshal(map[string]any{"favorites": p.favorites.List()})
		case "add":
			var tr TrackMetadata
			if req.Track != nil {
				tr = *req.Track
			} else {
				_, tr = p.player.GetState()
			}
			added, err := p.favorites.Add(tr)
			if err != nil {
				return nil, err
			}
			return json.Marshal(map[string]any{"added": added, "favorites": p.favorites.List()})
		case "remove":
			removed, err := p.favorites.Remove(req.Key)
			if err != nil {
				return nil, err
			}
			return json.Marshal(map[string]any{"removed": removed, "favorites": p.favorites.List()})
		default:
			return nil, fmt.Errorf("unknown media.favorites action %q", req.Action)
		}
	})

	env.RegisterCommand("media.history", func(_ context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req struct {
			Action string `json:"action"`
		}
		if len(params) > 0 {
			if err := json.Unmarshal(params, &req); err != nil {
				return nil, err
			}
		}
		if req.Action == "clear" {
			if err := p.history.Clear(); err != nil {
				return nil, err
			}
		}
		return json.Marshal(map[string]any{"history": p.history.List()})
	})

	env.RegisterCommand("media.local", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req struct {
			Action   string `json:"action"`
			Subdir   string `json:"subdir,omitempty"`
			Path     string `json:"path,omitempty"`
			Title    string `json:"title,omitempty"`
			Playlist string `json:"playlist,omitempty"`
		}
		if len(params) > 0 {
			if err := json.Unmarshal(params, &req); err != nil {
				return nil, err
			}
		}
		root := p.player.LocalMediaRoot()
		switch req.Action {
		case "", "list":
			files, err := ListLocalFiles(root, req.Subdir)
			if err != nil {
				return nil, err
			}
			return json.Marshal(map[string]any{"root": root, "files": files})
		case "play":
			if err := p.player.PlayLocalFile(p.playbackContext(ctx), req.Path, TrackMetadata{Title: req.Title}); err != nil {
				return nil, err
			}
			st, cur := p.player.GetState()
			return json.Marshal(map[string]any{"state": st, "track": cur})
		case "play_m3u":
			tracks, err := p.player.getLocalLibrary().parsePlaylist(req.Playlist)
			if err != nil {
				return nil, err
			}
			if len(tracks) == 0 {
				return nil, errors.New("playlist contained no valid local tracks")
			}
			if err := p.player.PlayQueueFrom(p.playbackContext(ctx), tracks, 0, 0, nil); err != nil {
				return nil, err
			}
			st, cur := p.player.GetState()
			return json.Marshal(map[string]any{"state": st, "track": cur, "queue_len": len(tracks)})
		default:
			return nil, fmt.Errorf("unknown media.local action %q", req.Action)
		}
	})

	env.RegisterCommand("audiobook.library", func(_ context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req struct {
			Action string     `json:"action"`
			Book   *Audiobook `json:"book,omitempty"`
			ID     string     `json:"id,omitempty"`
			Subdir string     `json:"subdir,omitempty"`
		}
		if len(params) > 0 {
			if err := json.Unmarshal(params, &req); err != nil {
				return nil, err
			}
		}
		switch req.Action {
		case "", "list":
			return json.Marshal(p.audiobooks.StatusSnapshot())
		case "add":
			if req.Book == nil {
				return nil, errors.New("audiobook.library add requires book")
			}
			added, err := p.audiobooks.Store().AddBook(*req.Book)
			if err != nil {
				return nil, err
			}
			return json.Marshal(map[string]any{"book": added, "books": p.audiobooks.Store().ListBooks()})
		case "remove":
			ok, err := p.audiobooks.Store().RemoveBook(req.ID)
			if err != nil {
				return nil, err
			}
			return json.Marshal(map[string]any{"removed": ok, "books": p.audiobooks.Store().ListBooks()})
		case "scan":
			books, err := p.audiobooks.Store().ScanLocalBooks(p.player.LocalMediaRoot(), req.Subdir)
			if err != nil {
				return nil, err
			}
			return json.Marshal(map[string]any{"scanned": books, "books": p.audiobooks.Store().ListBooks()})
		default:
			return nil, fmt.Errorf("unknown audiobook.library action %q", req.Action)
		}
	})

	env.RegisterCommand("audiobook.play", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req struct {
			Query  string `json:"query,omitempty"`
			BookID string `json:"book_id,omitempty"`
			Resume *bool  `json:"resume,omitempty"`
		}
		if len(params) > 0 {
			if err := json.Unmarshal(params, &req); err != nil {
				return nil, err
			}
		}
		q := req.BookID
		if q == "" {
			q = req.Query
		}
		resume := true
		if req.Resume != nil {
			resume = *req.Resume
		}
		book, ch, pos, err := p.audiobooks.PlayBook(p.playbackContext(ctx), q, resume)
		if err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{"book": book, "chapter_idx": ch, "position_sec": pos})
	})

	env.RegisterCommand("audiobook.pause", func(_ context.Context, _ json.RawMessage) (json.RawMessage, error) {
		p.audiobooks.SaveActiveProgress()
		if err := p.player.Pause(); err != nil {
			return nil, err
		}
		return json.Marshal(p.audiobooks.StatusSnapshot())
	})

	env.RegisterCommand("audiobook.chapter_next", func(_ context.Context, _ json.RawMessage) (json.RawMessage, error) {
		if err := p.audiobooks.NextChapter(); err != nil {
			return nil, err
		}
		st, cur := p.player.GetState()
		return json.Marshal(map[string]any{"state": st, "track": cur})
	})

	env.RegisterCommand("audiobook.chapter_prev", func(_ context.Context, _ json.RawMessage) (json.RawMessage, error) {
		if err := p.audiobooks.PrevChapter(); err != nil {
			return nil, err
		}
		st, cur := p.player.GetState()
		return json.Marshal(map[string]any{"state": st, "track": cur})
	})

	env.RegisterCommand("audiobook.bookmark_add", func(_ context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req struct {
			Note string `json:"note,omitempty"`
		}
		if len(params) > 0 {
			_ = json.Unmarshal(params, &req)
		}
		bm, err := p.audiobooks.AddCurrentBookmark(req.Note)
		if err != nil {
			return nil, err
		}
		return json.Marshal(bm)
	})

	env.RegisterCommand("audiobook.bookmarks", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req struct {
			Action     string `json:"action,omitempty"`
			BookID     string `json:"book_id,omitempty"`
			BookmarkID string `json:"bookmark_id,omitempty"`
		}
		if len(params) > 0 {
			if err := json.Unmarshal(params, &req); err != nil {
				return nil, err
			}
		}
		if req.Action == "jump" && req.BookmarkID != "" {
			bm, err := p.audiobooks.JumpToBookmark(p.playbackContext(ctx), req.BookmarkID)
			if err != nil {
				return nil, err
			}
			return json.Marshal(bm)
		}
		return json.Marshal(map[string]any{"bookmarks": p.audiobooks.Store().ListBookmarks(req.BookID)})
	})

	env.RegisterCommand("audiobook.sleep_timer", func(_ context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req struct {
			Minutes int  `json:"minutes"`
			Cancel  bool `json:"cancel,omitempty"`
		}
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, err
		}
		if req.Cancel || req.Minutes == 0 {
			cancelled := p.audiobooks.CancelSleepTimer()
			return json.Marshal(map[string]any{"cancelled": cancelled, "remaining_sec": 0})
		}
		until, err := p.audiobooks.SetSleepTimer(req.Minutes)
		if err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{"until": until, "remaining_sec": p.audiobooks.SleepTimerRemainingSec()})
	})

	return nil
}

func (p *Plugin) Start(ctx context.Context) error {
	p.setLifecycleContext(ctx)
	return nil
}

func (p *Plugin) Stop() error {
	p.setLifecycleContext(nil)
	if p.audiobooks != nil {
		p.audiobooks.Close()
	}
	if p.player != nil {
		return p.player.Stop()
	}
	return nil
}

func (p *Plugin) Settings() []plugin.Setting {
	return []plugin.Setting{
		{
			ID:          "allow_private_urls",
			Type:        plugin.Boolean,
			Default:     false,
			Runtime:     true,
			Description: "Allow LAN/private IP radio and media stream URLs (opt-in SSRF relaxation)",
		},
		{
			ID:          "local_media_root",
			Type:        plugin.String,
			Default:     "",
			Runtime:     true,
			Description: "Optional sandboxed root directory for local music and audiobook files",
		},
	}
}

func (p *Plugin) ApplySetting(id string, value json.RawMessage) error {
	if p.player == nil {
		return nil
	}
	switch id {
	case "allow_private_urls":
		var allow bool
		if err := json.Unmarshal(value, &allow); err != nil {
			return err
		}
		pol := p.player.URLPolicy()
		pol.AllowPrivateIPs = allow
		pol.AllowLoopback = allow
		p.player.SetURLPolicy(pol)
	case "local_media_root":
		var root string
		if err := json.Unmarshal(value, &root); err != nil {
			return err
		}
		p.player.SetLocalMediaRoot(root)
	}
	return nil
}
