package wakeword

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
)

// registerHandlers — API web-панели записи слов.
func (s *Service) registerHandlers(mux *http.ServeMux) {
	mux.HandleFunc("/", s.wrap(s.handleIndex))
	mux.HandleFunc("/api/words", s.wrap(s.handleWords))
	mux.HandleFunc("/api/record/word", s.wrap(s.handleRecordWord))
	mux.HandleFunc("/api/record/ambient", s.wrap(s.handleRecordAmbient))
	mux.HandleFunc("/api/takes", s.wrap(s.handleTakes))
	mux.HandleFunc("/api/train", s.wrap(s.handleTrain))
	mux.HandleFunc("/api/audio", s.wrap(s.handleAudio))
	mux.HandleFunc("/api/hits", s.wrap(s.handleHits))
}

// wrap применяет общие проверки безопасности (OQ-A03):
// - Проверка авторизации (Bearer token / ?token=), если s.cfg.AuthToken не пуст.
// - Защита от CSRF / Origin для мутирующих методов (POST, DELETE, PUT).
// - Ограничение размера тела запроса (MaxBytesReader).
func (s *Service) wrap(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.cfg.AuthToken == "" && !isLoopbackAddr(r.Host) {
			http.Error(w, "loopback Host required", http.StatusForbidden)
			return
		}
		// Ограничение тела запроса до 64 КБ
		r.Body = http.MaxBytesReader(w, r.Body, 64*1024)

		// Проверка Origin / CSRF для изменяющих методов
		if r.Method == http.MethodPost || r.Method == http.MethodDelete || r.Method == http.MethodPut {
			if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
				http.Error(w, "cross-site request forbidden", http.StatusForbidden)
				return
			}
			origin := r.Header.Get("Origin")
			if origin != "" {
				host := r.Host
				allowed := origin == "http://"+host || origin == "https://"+host ||
					strings.HasPrefix(origin, "http://127.0.0.1:") || strings.HasPrefix(origin, "http://localhost:")
				if !allowed {
					http.Error(w, "invalid origin", http.StatusForbidden)
					return
				}
			}
		}

		// Проверка токена авторизации (если задан)
		if s.cfg.AuthToken != "" {
			token := ""
			auth := r.Header.Get("Authorization")
			if strings.HasPrefix(auth, "Bearer ") {
				token = strings.TrimPrefix(auth, "Bearer ")
			} else {
				token = r.URL.Query().Get("token")
			}
			if subtle.ConstantTimeCompare([]byte(token), []byte(s.cfg.AuthToken)) != 1 {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
		}

		next(w, r)
	}
}

// handleIndex — web-панель (embedded HTML).
func (s *Service) handleIndex(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(pageHTML))
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
}

// handleWords: GET — список слов (без шаблонов), POST — добавить/изменить, DELETE — удалить.
func (s *Service) handleWords(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodDelete:
		var req struct {
			Name string `json:"name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Name == "" {
			writeErr(w, fmt.Errorf("expected {name}"))
			return
		}
		cleanName := SanitizeWordName(req.Name)
		if cleanName == "" {
			writeErr(w, fmt.Errorf("invalid word name"))
			return
		}

		words := s.det.Words()
		newWords := make([]Word, 0, len(words))
		for _, wd := range words {
			if wd.Name != cleanName {
				newWords = append(newWords, wd)
			}
		}
		if err := s.store.Save(newWords); err != nil {
			writeErr(w, err)
			return
		}
		s.det.SetWords(newWords)
		writeJSON(w, map[string]bool{"ok": true})

	case http.MethodGet:
		words := s.det.Words()
		type wordInfo struct {
			Name        string  `json:"name"`
			Enabled     bool    `json:"enabled"`
			Sensitivity float32 `json:"sensitivity"`
			Templates   int     `json:"templates"`
			Takes       int     `json:"takes"`
		}
		out := make([]wordInfo, 0, len(words))
		for _, wd := range words {
			out = append(out, wordInfo{
				Name: wd.Name, Enabled: wd.Enabled, Sensitivity: wd.Sensitivity,
				Templates: len(wd.Templates), Takes: len(s.store.ListTakes(wd.Name)),
			})
		}
		writeJSON(w, out)

	case http.MethodPost:
		var req struct {
			Name        string   `json:"name"`
			Enabled     *bool    `json:"enabled,omitempty"`
			Sensitivity *float32 `json:"sensitivity,omitempty"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Name == "" {
			writeErr(w, fmt.Errorf("expected {name, enabled?, sensitivity?}"))
			return
		}
		cleanName := SanitizeWordName(req.Name)
		if cleanName == "" {
			writeErr(w, fmt.Errorf("invalid word name"))
			return
		}

		words := s.det.Words()
		newWords := make([]Word, 0, len(words)+1)
		updated := false
		for _, wd := range words {
			if wd.Name == cleanName {
				wdCopy := wd
				if req.Enabled != nil {
					wdCopy.Enabled = *req.Enabled
				}
				if req.Sensitivity != nil {
					sens := *req.Sensitivity
					if sens < 0 {
						sens = 0
					}
					if sens > 1 {
						sens = 1
					}
					wdCopy.Sensitivity = sens
				}
				newWords = append(newWords, wdCopy)
				updated = true
			} else {
				newWords = append(newWords, wd)
			}
		}
		if !updated {
			enabled := true
			if req.Enabled != nil {
				enabled = *req.Enabled
			}
			sens := float32(0.5)
			if req.Sensitivity != nil {
				sens = *req.Sensitivity
			}
			newWords = append(newWords, Word{
				Name: cleanName, Enabled: enabled, Sensitivity: sens,
			})
		}

		if err := s.store.Save(newWords); err != nil {
			writeErr(w, err)
			return
		}
		s.det.SetWords(newWords)
		writeJSON(w, map[string]bool{"ok": true})

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleRecordWord: POST {word, seconds} — запись дубля с микрофонов станции.
func (s *Service) handleRecordWord(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.enroll == nil {
		writeErr(w, fmt.Errorf("audio capture is not available"))
		return
	}
	var req struct {
		Word    string `json:"word"`
		Seconds int    `json:"seconds"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Word == "" {
		writeErr(w, fmt.Errorf("expected {word, seconds}"))
		return
	}
	cleanWord := SanitizeWordName(req.Word)
	if cleanWord == "" {
		writeErr(w, fmt.Errorf("invalid word name"))
		return
	}
	// Ограничение длительности записи (1..10 секунд)
	if req.Seconds < 1 {
		req.Seconds = 1
	}
	if req.Seconds > 10 {
		req.Seconds = 10
	}

	s.recMu.Lock()
	if s.recording {
		s.recMu.Unlock()
		writeErr(w, fmt.Errorf("already recording"))
		return
	}
	s.recording = true
	s.recMu.Unlock()

	path, err := s.enroll.RecordTake(r.Context(), cleanWord, req.Seconds)

	s.recMu.Lock()
	s.recording = false
	s.recMu.Unlock()

	if err != nil {
		writeErr(w, err)
		return
	}
	s.lg.Printf("[wakeword] recorded take for %q: %s", cleanWord, path)
	writeJSON(w, map[string]string{"ok": "recorded", "path": path})
}

// handleRecordAmbient: POST {seconds} — запись фона комнаты.
func (s *Service) handleRecordAmbient(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Seconds int `json:"seconds"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, fmt.Errorf("expected {seconds}"))
		return
	}
	if req.Seconds < 1 {
		req.Seconds = 1
	}
	if req.Seconds > 10 {
		req.Seconds = 10
	}

	s.recMu.Lock()
	if s.recording {
		s.recMu.Unlock()
		writeErr(w, fmt.Errorf("already recording"))
		return
	}
	s.recording = true
	s.recMu.Unlock()

	path, err := s.enroll.RecordTake(r.Context(), "_ambient", req.Seconds)

	s.recMu.Lock()
	s.recording = false
	s.recMu.Unlock()

	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, map[string]string{"ok": "recorded", "path": path})
}

// handleTakes: GET ?word=X — список дублей; DELETE ?word=X&name=Y — удалить.
func (s *Service) handleTakes(w http.ResponseWriter, r *http.Request) {
	word := r.URL.Query().Get("word")
	cleanWord := SanitizeWordName(word)
	if cleanWord == "" {
		writeErr(w, fmt.Errorf("valid word required"))
		return
	}
	switch r.Method {
	case http.MethodGet:
		takes := s.store.ListTakes(cleanWord)
		writeJSON(w, takes)
	case http.MethodDelete:
		name := r.URL.Query().Get("name")
		if name == "" {
			writeErr(w, fmt.Errorf("name required"))
			return
		}
		if err := s.enroll.DeleteTake(cleanWord, name); err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, map[string]bool{"ok": true})
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleTrain: POST {word} — пересборка DTW-шаблонов из дублей.
// Выполняет BuildTemplates без захвата mutex детектора (OQ-A15) и применяет copy-on-write (OQ-A16).
func (s *Service) handleTrain(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Word string `json:"word"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Word == "" {
		writeErr(w, fmt.Errorf("expected {word}"))
		return
	}
	cleanWord := SanitizeWordName(req.Word)
	if cleanWord == "" {
		writeErr(w, fmt.Errorf("invalid word name"))
		return
	}

	words := s.det.Words()
	var existing *Word
	for i := range words {
		if words[i].Name == cleanWord {
			existing = &words[i]
			break
		}
	}

	// Обучение вне mutex (OQ-A15)
	_, err := s.enroll.BuildTemplates(cleanWord, existing)
	if err != nil {
		writeErr(w, err)
		return
	}

	templates := s.enroll.TakeTemplates(cleanWord)
	newWords := make([]Word, 0, len(words)+1)
	found := false
	for _, wd := range words {
		if wd.Name == cleanWord {
			wdCopy := wd
			wdCopy.Templates = templates
			newWords = append(newWords, wdCopy)
			found = true
		} else {
			newWords = append(newWords, wd)
		}
	}
	if !found {
		newWords = append(newWords, Word{
			Name: cleanWord, Enabled: true, Sensitivity: 0.5, Templates: templates,
		})
	}

	if err := s.store.Save(newWords); err != nil {
		writeErr(w, err)
		return
	}
	s.det.SetWords(newWords)
	s.lg.Printf("[wakeword] trained %q: %d template(s)", cleanWord, len(templates))
	writeJSON(w, map[string]any{"ok": true, "templates": len(templates)})
}

// handleAudio: GET ?word=X&name=Y — безопасное воспроизведение дубля в браузере (OQ-A03).
func (s *Service) handleAudio(w http.ResponseWriter, r *http.Request) {
	word := r.URL.Query().Get("word")
	name := r.URL.Query().Get("name")
	if word == "" || name == "" {
		http.Error(w, "word and name required", http.StatusBadRequest)
		return
	}
	f, info, err := s.store.SafeOpenTake(word, name)
	if err != nil {
		http.Error(w, "file not found or access denied", http.StatusNotFound)
		return
	}
	defer f.Close()

	w.Header().Set("Content-Type", "audio/wav")
	http.ServeContent(w, r, filepath.Base(name), info.ModTime(), f)
}

// handleHits: GET — последние срабатывания (кольцо в памяти).
func (s *Service) handleHits(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, s.det.recentHits())
}

// recentHits — последние срабатывания (хранятся в детекторе).
func (d *Detector) recentHits() []Hit {
	d.recentMu.Lock()
	defer d.recentMu.Unlock()
	out := make([]Hit, len(d.recentHitsList))
	copy(out, d.recentHitsList)
	return out
}

// pageHTML — web-панель записи слов (embedded, без внешних зависимостей).
// Полностью безопасна от XSS (OQ-A04): создание DOM-элементов через createElement,
// текстовое содержимое исключительно через textContent, обработчики событий через addEventListener.
const pageHTML = `<!DOCTYPE html>
<html lang="ru"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>OpenQuasar — слова активации</title>
<style>
body{font-family:system-ui,sans-serif;background:#16161f;color:#eee;margin:0;padding:24px;max-width:720px;margin:0 auto}
h1{font-size:22px} h2{font-size:16px;color:#9ab;margin-top:24px}
button{background:#6c5ce7;color:#fff;border:0;border-radius:8px;padding:10px 16px;margin:4px;cursor:pointer;font-size:14px}
button:disabled{opacity:.5}
input,select{background:#22222e;color:#eee;border:1px solid #444;border-radius:6px;padding:8px;font-size:14px}
.card{background:#1d1d28;border-radius:10px;padding:16px;margin:12px 0}
.row{display:flex;gap:8px;align-items:center;flex-wrap:wrap}
.small{color:#889;font-size:12px}
.status{min-height:18px;color:#fd7}
ul{list-style:none;padding:0}
li{display:flex;gap:8px;align-items:center;padding:4px 0}
</style></head><body>
<h1>Слова активации</h1>
<p class="small">Слово записывается микрофонами станции и обучается на ней же. После обучения скажите слово — станция начнёт слушать (пауза после слова обязательна).</p>

<div class="card">
<h2>Добавить слово</h2>
<div class="row"><input id="word" placeholder="Джарвис"><input id="sec" type="number" value="3" min="1" max="10" style="width:70px" title="секунды"> сек</div>
<div class="row">
<button id="btn-rec">🎙 Записать дубль</button>
<button id="btn-amb">Фон комнаты (8 c)</button>
<button id="btn-train">🧠 Обучить</button>
</div>
<p class="small">Минимум 6 дублей слова (лучше 10–15): с разных мест, громче и тише. Говорите сразу после нажатия.</p>
<div id="rec-status" class="status"></div>
</div>

<div class="card">
<h2>Слова</h2>
<ul id="words"></ul>
</div>

<div class="card">
<h2>Последние срабатывания</h2>
<ul id="hits" class="small"></ul>
</div>

<script>
async function api(path, body){
  const opt = body ? {method:'POST',headers:{'content-type':'application/json'},body:JSON.stringify(body)} : {method: body===undefined?'GET':undefined};
  const r = await fetch(path, opt);
  const t = await r.text();
  let j = null;
  try { j = t ? JSON.parse(t) : null; } catch(e){}
  if (!r.ok) throw new Error(j && j.error ? j.error : r.status);
  return j;
}

document.getElementById('btn-rec').addEventListener('click', rec);
document.getElementById('btn-amb').addEventListener('click', recAmb);
document.getElementById('btn-train').addEventListener('click', train);

async function rec(){
  const w = document.getElementById('word').value.trim();
  const sec = parseInt(document.getElementById('sec').value) || 3;
  if (!w) { alert('Введите слово'); return; }
  const st = document.getElementById('rec-status');
  st.textContent = 'Запись ' + sec + ' c — говорите слово!';
  try {
    await api('/api/record/word', {word: w, seconds: sec});
    st.textContent = 'Записано. Повторите ещё 5–14 раз.';
    refresh();
  } catch(e) {
    st.textContent = 'Ошибка записи: ' + e.message;
  }
}

async function recAmb(){
  const st = document.getElementById('rec-status');
  st.textContent = 'Запись фона...';
  try {
    await api('/api/record/ambient', {seconds: 8});
    st.textContent = 'Фон записан';
  } catch(e) {
    st.textContent = 'Ошибка: ' + e.message;
  }
}

async function train(){
  const w = document.getElementById('word').value.trim();
  if (!w) { alert('Введите слово'); return; }
  const st = document.getElementById('rec-status');
  st.textContent = 'Обучение (несколько секунд)...';
  try {
    const r = await api('/api/train', {word: w});
    st.textContent = 'Обучено: шаблонов ' + (r ? r.templates : 0);
    refresh();
  } catch(e) {
    st.textContent = 'Ошибка обучения: ' + e.message;
  }
}

function clearNode(node){
  while (node.firstChild) {
    node.removeChild(node.firstChild);
  }
}

async function refresh(){
  try {
    const words = await api('/api/words');
    const ul = document.getElementById('words');
    clearNode(ul);
    for (const w of (words || [])){
      const li = document.createElement('li');

      const chk = document.createElement('input');
      chk.type = 'checkbox';
      chk.checked = !!w.enabled;
      chk.addEventListener('change', () => toggle(w.name, chk.checked));
      li.appendChild(chk);

      const b = document.createElement('b');
      b.textContent = ' ' + w.name;
      li.appendChild(b);

      const info = document.createElement('span');
      info.textContent = ' — шаблонов: ' + w.templates + ', дублей: ' + w.takes + ' ';
      li.appendChild(info);

      const range = document.createElement('input');
      range.type = 'range';
      range.min = '0';
      range.max = '100';
      range.value = String(Math.round((w.sensitivity || 0) * 100));
      range.addEventListener('change', () => sens(w.name, range.value));
      li.appendChild(range);

      const a = document.createElement('a');
      a.textContent = ' ▶ take_01';
      a.href = '/api/audio?word=' + encodeURIComponent(w.name) + '&name=take_01.wav';
      li.appendChild(a);

      const delBtn = document.createElement('button');
      delBtn.textContent = '✕';
      delBtn.addEventListener('click', () => del(w.name));
      li.appendChild(delBtn);

      ul.appendChild(li);
    }

    const hits = await api('/api/hits');
    const h = document.getElementById('hits');
    clearNode(h);
    for (const hit of (hits || []).slice().reverse()){
      const li = document.createElement('li');
      const timeStr = new Date(hit.at * 1000).toLocaleTimeString();
      li.textContent = timeStr + ' — ' + hit.word + ' (score ' + (hit.score ? hit.score.toFixed(2) : '0') + ')';
      h.appendChild(li);
    }
  } catch(e) {
    console.error(e);
  }
}

async function toggle(w, v){
  await api('/api/words', {name: w, enabled: v});
  refresh();
}

async function sens(w, v){
  await api('/api/words', {name: w, sensitivity: parseFloat(v) / 100});
}

async function del(w){
  if (confirm('Удалить слово ' + w + '?')){
    await fetch('/api/words', {
      method: 'DELETE',
      headers: {'content-type': 'application/json'},
      body: JSON.stringify({name: w})
    }).catch(() => {});
    refresh();
  }
}

refresh();
setInterval(refresh, 5000);
</script></body></html>`
