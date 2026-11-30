package speechkit_test

// Тесты 10.1: ограниченный поток SynthesizeReader — границы лимита,
// выравнивание, сетевые ошибки, закрытие (задача 10.1).

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"openquasar/compatibility/speechkit"
)

// 6. Ответ меньше лимита — читается полностью, EOF честный.
func TestLimit_BelowLimit(t *testing.T) {
	c := streamClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte{1, 2, 3})
	})
	body, err := c.SynthesizeReader(context.Background(), speechkit.SynthesizeRequest{Text: "x"})
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(body)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(data) != 3 {
		t.Fatalf("expected 3 bytes, got %d", len(data))
	}
	body.Close()
}

// 7. Ответ РОВНО на лимите — легитимен: все данные читаются, следующий
// Read даёт io.EOF (без ложной ошибки превышения).
func TestLimit_ExactLimitIsLegitimate(t *testing.T) {
	c := streamClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write(make([]byte, speechkit.MaxResponseBytes))
	})
	body, err := c.SynthesizeReader(context.Background(), speechkit.SynthesizeRequest{Text: "x"})
	if err != nil {
		t.Fatal(err)
	}
	total := int64(0)
	buf := make([]byte, 64*1024)
	for {
		n, err := body.Read(buf)
		total += int64(n)
		if err != nil {
			if !errors.Is(err, io.EOF) {
				t.Fatalf("exact-limit response must end with io.EOF, got %v", err)
			}
			break
		}
	}
	if total != speechkit.MaxResponseBytes {
		t.Fatalf("expected %d bytes, got %d", speechkit.MaxResponseBytes, total)
	}
	body.Close()
}

// 8. Ответ на один байт больше лимита — явная ошибка превышения
// (повреждённый обрезанный LPCM не отдаётся читателю).
func TestLimit_OneByteOverIsError(t *testing.T) {
	c := streamClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write(make([]byte, speechkit.MaxResponseBytes+1))
	})
	body, err := c.SynthesizeReader(context.Background(), speechkit.SynthesizeRequest{Text: "x"})
	if err != nil {
		t.Fatal(err)
	}
	total := int64(0)
	buf := make([]byte, 64*1024)
	for {
		n, err := body.Read(buf)
		total += int64(n)
		if err != nil {
			if !strings.Contains(err.Error(), "exceeded") {
				t.Fatalf("expected exceeded-limit error, got %v", err)
			}
			break
		}
	}
	if total > speechkit.MaxResponseBytes {
		t.Fatalf("exceeded bytes must not be delivered to the reader, read %d", total)
	}
	body.Close()
}

// 9. Ошибка сетевого чтения пробрасывается как есть (не превращается в EOF).
func TestLimit_NetworkReadErrorPropagates(t *testing.T) {
	netErr := errors.New("connection reset by peer")
	c := streamClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte{1, 2})
		w.(http.Flusher).Flush()
		// Обрываем соединение без завершения ответа:
		panic(http.ErrAbortHandler) // HTTP/1.1: рвёт соединение, клиент получает ошибку чтения
	})
	body, err := c.SynthesizeReader(context.Background(), speechkit.SynthesizeRequest{Text: "x"})
	if err != nil {
		t.Fatal(err)
	}
	total := int64(0)
	var lastErr error
	buf := make([]byte, 16)
	for {
		n, err := body.Read(buf)
		total += int64(n)
		if err != nil {
			lastErr = err
			break
		}
	}
	_ = netErr
	if lastErr == nil || errors.Is(lastErr, io.EOF) {
		t.Fatalf("network read error must not be reported as EOF, got %v", lastErr)
	}
	_ = total
	body.Close()
}

// 11. Нечётный размер LPCM читается без искажений (выравнивание не
// перекрашивает данные; лимит чётный, граница — по сэмплам).
func TestLimit_OddSizedBodyIsReadable(t *testing.T) {
	c := streamClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte{1, 2, 3}) // 3 байта — нечётное
	})
	body, err := c.SynthesizeReader(context.Background(), speechkit.SynthesizeRequest{Text: "x"})
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) != 3 || data[0] != 1 {
		t.Fatalf("odd-sized body must be delivered intact, got % x", data)
	}
	body.Close()
}
