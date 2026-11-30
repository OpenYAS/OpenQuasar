package media

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"
	"sync"
	"time"
)

const maxBookmarksPerLibrary = 200

type AudiobookChapter struct {
	Index       int    `json:"index"`
	Title       string `json:"title"`
	LocalPath   string `json:"local_path,omitempty"`
	URL         string `json:"url,omitempty"`
	DurationSec int    `json:"duration_sec,omitempty"`
}

type Audiobook struct {
	ID        string             `json:"id"`
	Title     string             `json:"title"`
	Author    string             `json:"author,omitempty"`
	Chapters  []AudiobookChapter `json:"chapters"`
	CreatedAt time.Time          `json:"created_at"`
}

type BookProgress struct {
	BookID      string    `json:"book_id"`
	ChapterIdx  int       `json:"chapter_idx"`
	PositionSec int       `json:"position_sec"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type Bookmark struct {
	ID          string    `json:"id"`
	BookID      string    `json:"book_id"`
	ChapterIdx  int       `json:"chapter_idx"`
	PositionSec int       `json:"position_sec"`
	Note        string    `json:"note,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}

type persistedAudiobooks struct {
	Books     []Audiobook             `json:"books,omitempty"`
	Progress  map[string]BookProgress `json:"progress,omitempty"`
	Bookmarks []Bookmark              `json:"bookmarks,omitempty"`
}

type AudiobookStore struct {
	mu    sync.Mutex
	path  string
	state persistedAudiobooks
}

func NewAudiobookStore(path string) *AudiobookStore {
	s := &AudiobookStore{
		path: path,
		state: persistedAudiobooks{
			Progress: make(map[string]BookProgress),
		},
	}
	if path != "" {
		if raw, err := readFileSmall(path); err == nil {
			_ = jsonUnmarshalStrict(raw, &s.state)
		}
	}
	if s.state.Progress == nil {
		s.state.Progress = make(map[string]BookProgress)
	}
	return s
}

func (s *AudiobookStore) saveLocked() error {
	return writeJSONAtomic(s.path, s.state)
}

func shortBookID(prefix string) string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return prefix + "_" + hex.EncodeToString(b[:])
}

func (s *AudiobookStore) ListBooks() []Audiobook {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Audiobook, len(s.state.Books))
	copy(out, s.state.Books)
	return out
}

func (s *AudiobookStore) GetBook(id string) (Audiobook, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, b := range s.state.Books {
		if b.ID == id {
			return b, true
		}
	}
	return Audiobook{}, false
}

func (s *AudiobookStore) FindBook(query string) (Audiobook, bool) {
	q := strings.ToLower(strings.TrimSpace(query))
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.state.Books) == 0 {
		return Audiobook{}, false
	}
	if q == "" {
		return s.state.Books[0], true
	}
	for _, b := range s.state.Books {
		if b.ID == query || strings.Contains(strings.ToLower(b.Title), q) || strings.Contains(strings.ToLower(b.Author), q) {
			return b, true
		}
	}
	return Audiobook{}, false
}

func (s *AudiobookStore) AddBook(book Audiobook) (Audiobook, error) {
	book.Title = strings.TrimSpace(book.Title)
	book.Author = strings.TrimSpace(book.Author)
	if book.Title == "" || len(book.Chapters) == 0 {
		return Audiobook{}, errors.New("audiobook requires title and at least one chapter")
	}
	if book.ID == "" {
		book.ID = shortBookID("book")
	}
	if book.CreatedAt.IsZero() {
		book.CreatedAt = time.Now()
	}
	for i := range book.Chapters {
		book.Chapters[i].Index = i
		if strings.TrimSpace(book.Chapters[i].Title) == "" {
			book.Chapters[i].Title = fmt.Sprintf("Глава %d", i+1)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.state.Books {
		if s.state.Books[i].ID == book.ID {
			s.state.Books[i] = book
			return book, s.saveLocked()
		}
	}
	s.state.Books = append(s.state.Books, book)
	return book, s.saveLocked()
}

func (s *AudiobookStore) RemoveBook(id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, b := range s.state.Books {
		if b.ID == id {
			s.state.Books = append(s.state.Books[:i], s.state.Books[i+1:]...)
			delete(s.state.Progress, id)
			return true, s.saveLocked()
		}
	}
	return false, nil
}

func (s *AudiobookStore) GetProgress(bookID string) (BookProgress, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.state.Progress[bookID]
	return p, ok
}

func (s *AudiobookStore) SaveProgress(p BookProgress) error {
	if p.BookID == "" {
		return errors.New("book_id is required")
	}
	if p.ChapterIdx < 0 {
		p.ChapterIdx = 0
	}
	if p.PositionSec < 0 {
		p.PositionSec = 0
	}
	p.UpdatedAt = time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state.Progress[p.BookID] = p
	return s.saveLocked()
}

func (s *AudiobookStore) AllProgress() map[string]BookProgress {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]BookProgress, len(s.state.Progress))
	for k, v := range s.state.Progress {
		out[k] = v
	}
	return out
}

func (s *AudiobookStore) AddBookmark(bm Bookmark) (Bookmark, error) {
	if bm.BookID == "" {
		return Bookmark{}, errors.New("bookmark requires book_id")
	}
	if bm.ID == "" {
		bm.ID = shortBookID("bm")
	}
	if bm.CreatedAt.IsZero() {
		bm.CreatedAt = time.Now()
	}
	if bm.ChapterIdx < 0 {
		bm.ChapterIdx = 0
	}
	if bm.PositionSec < 0 {
		bm.PositionSec = 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.state.Bookmarks) >= maxBookmarksPerLibrary {
		s.state.Bookmarks = s.state.Bookmarks[1:]
	}
	s.state.Bookmarks = append(s.state.Bookmarks, bm)
	return bm, s.saveLocked()
}

func (s *AudiobookStore) ListBookmarks(bookID string) []Bookmark {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Bookmark
	for _, bm := range s.state.Bookmarks {
		if bookID == "" || bm.BookID == bookID {
			out = append(out, bm)
		}
	}
	return out
}

func (s *AudiobookStore) GetBookmark(id string) (Bookmark, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, bm := range s.state.Bookmarks {
		if bm.ID == id {
			return bm, true
		}
	}
	return Bookmark{}, false
}

// ScanLocalBooks discovers audiobooks organized as subdirectories with audio chapters
// inside rootDir (defaulting to relSubdir if provided, or "audiobooks").
func (s *AudiobookStore) ScanLocalBooks(rootDir, relSubdir string) ([]Audiobook, error) {
	if strings.TrimSpace(relSubdir) == "" {
		relSubdir = "audiobooks"
	}
	entries, err := ListLocalFiles(rootDir, relSubdir)
	if err != nil {
		return nil, err
	}
	grouped := make(map[string][]LocalMediaEntry)
	for _, e := range entries {
		dir := path.Dir(e.RelPath)
		bookTitle := path.Base(dir)
		if dir == "." || bookTitle == "" || bookTitle == "." {
			bookTitle = e.Name
		}
		grouped[bookTitle] = append(grouped[bookTitle], e)
	}
	names := make([]string, 0, len(grouped))
	for name := range grouped {
		names = append(names, name)
	}
	sort.Strings(names)

	var added []Audiobook
	for _, title := range names {
		files := grouped[title]
		chapters := make([]AudiobookChapter, 0, len(files))
		for i, f := range files {
			chapters = append(chapters, AudiobookChapter{
				Index:     i,
				Title:     f.Name,
				LocalPath: f.RelPath,
			})
		}
		if existing, ok := s.FindBook(title); ok && existing.Title == title {
			added = append(added, existing)
			continue
		}
		book, err := s.AddBook(Audiobook{
			Title:    title,
			Chapters: chapters,
		})
		if err == nil {
			added = append(added, book)
		}
	}
	return added, nil
}

type AudiobookController struct {
	mu         sync.Mutex
	player     *MediaPlayer
	store      *AudiobookStore
	activeBook string
	sleepTimer *time.Timer
	sleepUntil time.Time
	sleepGen   uint64
}

func NewAudiobookController(player *MediaPlayer, store *AudiobookStore) *AudiobookController {
	return &AudiobookController{
		player: player,
		store:  store,
	}
}

func (c *AudiobookController) Store() *AudiobookStore { return c.store }

func (c *AudiobookController) Close() {
	c.SaveActiveProgress()
	c.CancelSleepTimer()
}

func (c *AudiobookController) PlayBook(ctx context.Context, query string, resume bool) (Audiobook, int, int, error) {
	if c.player == nil || c.store == nil {
		return Audiobook{}, 0, 0, errors.New("audiobook service unavailable")
	}
	book, ok := c.store.FindBook(query)
	if !ok {
		return Audiobook{}, 0, 0, errors.New("аудиокнига не найдена")
	}
	_, active := c.player.GetState()
	if active.BookID != book.ID {
		c.saveProgress(active)
	}
	chapterIdx := 0
	posSec := 0
	if resume {
		if prog, has := c.store.GetProgress(book.ID); has {
			if prog.ChapterIdx >= 0 && prog.ChapterIdx < len(book.Chapters) {
				chapterIdx = prog.ChapterIdx
				posSec = prog.PositionSec
			}
		}
	}

	tracks := make([]TrackMetadata, len(book.Chapters))
	pol := c.player.URLPolicy()
	localRoot := c.player.LocalMediaRoot()
	for i, ch := range book.Chapters {
		meta := TrackMetadata{
			Title:       ch.Title,
			Artist:      book.Author,
			Album:       book.Title,
			Type:        "audiobook",
			DurationSec: ch.DurationSec,
			BookID:      book.ID,
			Chapter:     i,
		}
		if ch.LocalPath != "" {
			rel, _, err := ResolveSafeLocalFile(localRoot, ch.LocalPath)
			if err != nil {
				return Audiobook{}, 0, 0, fmt.Errorf("chapter %d invalid local file: %w", i+1, err)
			}
			meta.LocalPath = rel
			meta.URL = localURLScheme + rel
		} else if ch.URL != "" {
			u, err := ValidateMediaURL(ctx, ch.URL, pol)
			if err != nil {
				return Audiobook{}, 0, 0, fmt.Errorf("chapter %d blocked URL: %w", i+1, err)
			}
			meta.URL = u.String()
		} else {
			return Audiobook{}, 0, 0, fmt.Errorf("chapter %d missing media source", i+1)
		}
		tracks[i] = meta
	}

	if err := c.player.PlayQueueFrom(ctx, tracks, chapterIdx, posSec, nil); err != nil {
		return Audiobook{}, 0, 0, err
	}
	c.mu.Lock()
	c.activeBook = book.ID
	c.mu.Unlock()
	_ = c.store.SaveProgress(BookProgress{BookID: book.ID, ChapterIdx: chapterIdx, PositionSec: posSec})
	return book, chapterIdx, posSec, nil
}

func (c *AudiobookController) SaveActiveProgress() {
	if c.player == nil || c.store == nil {
		return
	}
	_, meta := c.player.GetState()
	c.saveProgress(meta)
}

func (c *AudiobookController) saveProgress(meta TrackMetadata) {
	if meta.Type != "audiobook" || meta.BookID == "" {
		return
	}
	_ = c.store.SaveProgress(BookProgress{
		BookID:      meta.BookID,
		ChapterIdx:  meta.Chapter,
		PositionSec: meta.PositionSec,
	})
}

func (c *AudiobookController) NextChapter() error {
	c.SaveActiveProgress()
	return c.player.Next()
}

func (c *AudiobookController) PrevChapter() error {
	c.SaveActiveProgress()
	return c.player.Prev()
}

func (c *AudiobookController) AddCurrentBookmark(note string) (Bookmark, error) {
	if c.player == nil || c.store == nil {
		return Bookmark{}, errors.New("audiobook service unavailable")
	}
	st, meta := c.player.GetState()
	if st == StateStopped || meta.Type != "audiobook" || meta.BookID == "" {
		return Bookmark{}, errors.New("сейчас не воспроизводится аудиокнига")
	}
	bm := Bookmark{
		BookID:      meta.BookID,
		ChapterIdx:  meta.Chapter,
		PositionSec: meta.PositionSec,
		Note:        strings.TrimSpace(note),
	}
	saved, err := c.store.AddBookmark(bm)
	if err != nil {
		return Bookmark{}, err
	}
	_ = c.store.SaveProgress(BookProgress{
		BookID:      meta.BookID,
		ChapterIdx:  meta.Chapter,
		PositionSec: meta.PositionSec,
	})
	return saved, nil
}

func (c *AudiobookController) JumpToBookmark(ctx context.Context, bookmarkID string) (Bookmark, error) {
	bm, ok := c.store.GetBookmark(bookmarkID)
	if !ok {
		return Bookmark{}, errors.New("закладка не найдена")
	}
	_ = c.store.SaveProgress(BookProgress{
		BookID:      bm.BookID,
		ChapterIdx:  bm.ChapterIdx,
		PositionSec: bm.PositionSec,
	})
	_, _, _, err := c.PlayBook(ctx, bm.BookID, true)
	return bm, err
}

func (c *AudiobookController) SetSleepTimer(minutes int) (time.Time, error) {
	if minutes <= 0 || minutes > 480 {
		return time.Time{}, errors.New("таймер сна должен быть от 1 до 480 минут")
	}
	return c.SetSleepTimerDuration(time.Duration(minutes) * time.Minute)
}

func (c *AudiobookController) SetSleepTimerDuration(d time.Duration) (time.Time, error) {
	if d <= 0 {
		return time.Time{}, errors.New("некорректная длительность таймера сна")
	}
	if c.player == nil || c.store == nil {
		return time.Time{}, errors.New("audiobook service unavailable")
	}
	_, active := c.player.GetState()
	if active.Type != "audiobook" || active.BookID == "" {
		return time.Time{}, errors.New("сейчас не воспроизводится аудиокнига")
	}
	c.mu.Lock()
	if c.sleepTimer != nil {
		c.sleepTimer.Stop()
	}
	c.sleepGen++
	gen := c.sleepGen
	until := time.Now().Add(d)
	c.sleepUntil = until
	c.sleepTimer = time.AfterFunc(d, func() {
		c.mu.Lock()
		if c.sleepGen != gen {
			c.mu.Unlock()
			return
		}
		c.sleepTimer = nil
		c.sleepUntil = time.Time{}
		c.mu.Unlock()
		if meta, ok := c.player.pause(active.BookID); ok {
			c.saveProgress(meta)
		}
	})
	c.mu.Unlock()
	return until, nil
}

func (c *AudiobookController) CancelSleepTimer() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sleepTimer == nil {
		return false
	}
	c.sleepTimer.Stop()
	c.sleepTimer = nil
	c.sleepUntil = time.Time{}
	c.sleepGen++
	return true
}

func (c *AudiobookController) SleepTimerRemainingSec() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sleepUntil.IsZero() {
		return 0
	}
	rem := int(time.Until(c.sleepUntil).Seconds())
	if rem < 0 {
		return 0
	}
	return rem
}

func (c *AudiobookController) StatusSnapshot() map[string]any {
	c.mu.Lock()
	activeID := c.activeBook
	sleepSec := 0
	if !c.sleepUntil.IsZero() {
		if s := int(time.Until(c.sleepUntil).Seconds()); s > 0 {
			sleepSec = s
		}
	}
	c.mu.Unlock()
	return map[string]any{
		"active_book_id":  activeID,
		"books":           c.store.ListBooks(),
		"progress":        c.store.AllProgress(),
		"bookmarks":       c.store.ListBookmarks(""),
		"sleep_timer_sec": sleepSec,
	}
}
