"""Opt-in loopback recognizer for 16 kHz mono PCM16LE."""

import argparse
from http.server import BaseHTTPRequestHandler, HTTPServer
import json
import os
from pathlib import Path
import select
import threading
import time

from vosk import KaldiRecognizer, Model, SetLogLevel

MAX_AUDIO_BYTES = 16 * 32000
FRAME_BYTES = 640
RECOGNIZE_DEADLINE_SEC = 5.0
STREAM_IDLE_TIMEOUT_SEC = 5.0
STREAM_TOTAL_DEADLINE_SEC = 21.0
MAX_DEFAULT_CONCURRENT = 2


class StreamProtocolError(Exception):
    """Raised when a streaming PCM request violates framing or size rules."""


class Server(HTTPServer):
    allow_reuse_address = True

    def __init__(self, server_address, handler_cls, model, max_concurrent=MAX_DEFAULT_CONCURRENT, grammar_json=None):
        self.model = model
        self.grammar_json = grammar_json
        self.max_concurrent = max(1, min(8, int(max_concurrent)))
        self.decoder_sem = threading.BoundedSemaphore(self.max_concurrent)
        self.worker_sem = threading.BoundedSemaphore(max(self.max_concurrent * 2 + 2, 6))
        super().__init__(server_address, handler_cls)

    def new_recognizer(self):
        if self.grammar_json:
            return KaldiRecognizer(self.model, 16000, self.grammar_json)
        return KaldiRecognizer(self.model, 16000)

    def get_request(self):
        connection, address = super().get_request()
        connection.settimeout(5)
        return connection, address

    def process_request(self, request, client_address):
        if not self.worker_sem.acquire(blocking=False):
            try:
                request.sendall(
                    b"HTTP/1.1 503 Service Unavailable\r\n"
                    b"Content-Length: 0\r\n"
                    b"Connection: close\r\n\r\n"
                )
            except OSError:
                pass
            self.shutdown_request(request)
            return
        t = threading.Thread(target=self._worker, args=(request, client_address), daemon=True)
        t.start()

    def _worker(self, request, client_address):
        try:
            self.finish_request(request, client_address)
        except Exception:
            self.handle_error(request, client_address)
        finally:
            self.shutdown_request(request)
            self.worker_sem.release()


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *_args):
        pass

    def do_GET(self):
        if self.path == "/health":
            payload = json.dumps(
                {"status": "ok", "grammar_enabled": bool(self.server.grammar_json)},
                ensure_ascii=False,
            ).encode("utf-8")
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(payload)))
            self.end_headers()
            self.wfile.write(payload)
            return
        self.send_response(404)
        self.send_header("Content-Length", "0")
        self.end_headers()

    def _parse_content_length(self):
        lengths = self.headers.get_all("Content-Length", [])
        if len(lengths) != 1 or not lengths[0].isascii() or not lengths[0].isdigit() or len(lengths[0]) > 6:
            return None
        size = int(lengths[0])
        if not 0 < size <= MAX_AUDIO_BYTES or size % 2:
            return None
        return size

    def _read_exact(self, length, deadline, idle_timeout=None):
        buf = bytearray()
        while len(buf) < length:
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                raise TimeoutError("deadline exceeded")
            timeout = min(remaining, idle_timeout) if idle_timeout is not None else remaining
            self.connection.settimeout(timeout)
            part = self.rfile.read1(length - len(buf))
            if not part:
                raise EOFError("unexpected end of stream")
            buf.extend(part)
        return bytes(buf)

    def _iter_fixed_body(self, size, deadline):
        remaining = size
        while remaining > 0:
            chunk = self._read_exact(min(remaining, FRAME_BYTES), deadline, STREAM_IDLE_TIMEOUT_SEC)
            remaining -= len(chunk)
            yield chunk

    def _iter_chunked_body(self, deadline):
        total = 0
        while True:
            remaining_total = deadline - time.monotonic()
            if remaining_total <= 0:
                raise TimeoutError("deadline exceeded")
            self.connection.settimeout(min(remaining_total, STREAM_IDLE_TIMEOUT_SEC))
            line = self.rfile.readline(129)
            if not line or len(line) > 128 or not line.endswith(b"\n"):
                raise StreamProtocolError("invalid chunk header")
            size_part = line.rstrip(b"\r\n").split(b";", 1)[0].strip()
            if not size_part or len(size_part) > 8:
                raise StreamProtocolError("invalid chunk size")
            try:
                chunk_size = int(size_part, 16)
            except ValueError as exc:
                raise StreamProtocolError("non-hex chunk size") from exc
            if chunk_size < 0 or total + chunk_size > MAX_AUDIO_BYTES:
                raise StreamProtocolError("audio exceeds maximum duration")
            if chunk_size == 0:
                while True:
                    trailer = self.rfile.readline(129)
                    if not trailer:
                        raise EOFError("missing chunk terminator")
                    if trailer in (b"\r\n", b"\n"):
                        return
                    if len(trailer) > 128:
                        raise StreamProtocolError("oversized chunk trailer")
            left = chunk_size
            while left > 0:
                part = self._read_exact(min(left, FRAME_BYTES), deadline, STREAM_IDLE_TIMEOUT_SEC)
                left -= len(part)
                total += len(part)
                yield part
            crlf = self._read_exact(2, deadline, STREAM_IDLE_TIMEOUT_SEC)
            if crlf != b"\r\n":
                raise StreamProtocolError("malformed chunk terminator")

    def _write_ndjson_chunk(self, payload):
        raw = (json.dumps(payload, ensure_ascii=False) + "\n").encode("utf-8")
        self.wfile.write(f"{len(raw):x}\r\n".encode("ascii") + raw + b"\r\n")
        self.wfile.flush()

    def _finish_chunked(self):
        self.wfile.write(b"0\r\n\r\n")
        self.wfile.flush()

    def _fail(self, code):
        self.close_connection = True
        self.send_error(code)

    def do_POST(self):
        if self.path == "/recognize":
            self._handle_recognize()
        elif self.path == "/recognize/stream":
            self._handle_recognize_stream()
        else:
            self._fail(404)

    def _handle_recognize(self):
        if self.headers.get("Content-Type") != "application/octet-stream" or self.headers.get("Transfer-Encoding"):
            self._fail(415)
            return
        size = self._parse_content_length()
        if size is None:
            self._fail(400)
            return
        if not self.server.decoder_sem.acquire(timeout=0.05):
            self._fail(429)
            return

        deadline = time.monotonic() + RECOGNIZE_DEADLINE_SEC
        try:
            decoder = self.server.new_recognizer()
            segments = []
            for offset in range(0, size, FRAME_BYTES):
                frame = self._read_exact(min(size - offset, FRAME_BYTES), deadline)
                if decoder.AcceptWaveform(frame):
                    segments.append(json.loads(decoder.Result())["text"])
            if time.monotonic() >= deadline or select.select([self.connection], [], [], 0)[0]:
                self.close_connection = True
                return
            segments.append(json.loads(decoder.FinalResult())["text"])
            if time.monotonic() >= deadline or select.select([self.connection], [], [], 0)[0]:
                self.close_connection = True
                return
            data = json.dumps({"text": " ".join(filter(None, segments))}, ensure_ascii=False).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)
            self.wfile.flush()
        except (OSError, EOFError, TimeoutError):
            self.close_connection = True
            return
        finally:
            self.server.decoder_sem.release()

    def _handle_recognize_stream(self):
        if self.headers.get("Content-Type") != "application/octet-stream":
            self._fail(415)
            return
        te_headers = self.headers.get_all("Transfer-Encoding", [])
        cl_headers = self.headers.get_all("Content-Length", [])
        if te_headers:
            if len(te_headers) != 1 or te_headers[0].strip().lower() != "chunked":
                self._fail(415)
                return
            if cl_headers:
                self._fail(400)
                return
            chunked_input = True
            fixed_size = None
        else:
            chunked_input = False
            fixed_size = self._parse_content_length()
            if fixed_size is None:
                self._fail(400)
                return

        if not self.server.decoder_sem.acquire(timeout=0.05):
            self._fail(429)
            return

        try:
            self.send_response(200)
            self.send_header("Content-Type", "application/x-ndjson")
            self.send_header("Transfer-Encoding", "chunked")
            self.send_header("Cache-Control", "no-store")
            self.end_headers()
            self.wfile.flush()

            deadline = time.monotonic() + STREAM_TOTAL_DEADLINE_SEC
            decoder = self.server.new_recognizer()
            segments = []
            pending = bytearray()
            total = 0
            last_partial = ""
            body_iter = (
                self._iter_chunked_body(deadline)
                if chunked_input
                else self._iter_fixed_body(fixed_size, deadline)
            )
            for chunk in body_iter:
                total += len(chunk)
                pending.extend(chunk)
                while len(pending) >= FRAME_BYTES:
                    frame = bytes(pending[:FRAME_BYTES])
                    del pending[:FRAME_BYTES]
                    if decoder.AcceptWaveform(frame):
                        text = json.loads(decoder.Result()).get("text", "")
                        if text:
                            segments.append(text)
                        candidate = " ".join(segments)
                    else:
                        partial = json.loads(decoder.PartialResult()).get("partial", "")
                        parts = [*segments, partial] if partial else segments
                        candidate = " ".join(filter(None, parts))
                    if candidate and candidate != last_partial:
                        last_partial = candidate
                        self._write_ndjson_chunk({"type": "partial", "text": candidate})

            if total == 0 or total % 2 != 0 or total > MAX_AUDIO_BYTES:
                self._write_ndjson_chunk({"type": "error", "error": "invalid audio stream"})
                self._finish_chunked()
                return
            if pending:
                if decoder.AcceptWaveform(bytes(pending)):
                    text = json.loads(decoder.Result()).get("text", "")
                    if text:
                        segments.append(text)
            if time.monotonic() >= deadline or select.select([self.connection], [], [], 0)[0]:
                self.close_connection = True
                return
            final_seg = json.loads(decoder.FinalResult()).get("text", "")
            if final_seg:
                segments.append(final_seg)
            if time.monotonic() >= deadline or select.select([self.connection], [], [], 0)[0]:
                self.close_connection = True
                return
            self._write_ndjson_chunk({"type": "final", "text": " ".join(filter(None, segments))})
            self._finish_chunked()
        except (StreamProtocolError, EOFError, TimeoutError) as exc:
            self.close_connection = True
            try:
                self._write_ndjson_chunk({"type": "error", "error": str(exc)})
                self._finish_chunked()
            except OSError:
                return
        except OSError:
            self.close_connection = True
            return
        finally:
            self.server.decoder_sem.release()


def load_grammar_json(grammar_file):
    if not grammar_file:
        env_raw = os.environ.get("VOSK_GRAMMAR", "").strip()
        if not env_raw:
            return None
        phrases = json.loads(env_raw)
    else:
        phrases = json.loads(Path(grammar_file).read_text(encoding="utf-8-sig"))
    if not isinstance(phrases, list) or not phrases or len(phrases) > 2048:
        raise ValueError("grammar must be a non-empty JSON array of at most 2048 strings")
    cleaned = []
    for item in phrases:
        if not isinstance(item, str) or not item.strip() or len(item) > 128:
            raise ValueError("each grammar phrase must be a non-empty string up to 128 chars")
        cleaned.append(item.strip().lower())
    return json.dumps(cleaned, ensure_ascii=False)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--model", required=True, type=Path)
    parser.add_argument("--port", required=True, type=int)
    parser.add_argument("--pid-file", required=True, type=Path)
    parser.add_argument("--max-concurrent", type=int, default=MAX_DEFAULT_CONCURRENT)
    parser.add_argument("--grammar-file", type=Path, help="Optional JSON array of phrases for opt-in constrained decoding")
    args = parser.parse_args()
    grammar_json = load_grammar_json(args.grammar_file)
    SetLogLevel(-1)
    model = Model(str(args.model))
    with Server(("127.0.0.1", args.port), Handler, model, max_concurrent=args.max_concurrent, grammar_json=grammar_json) as server:
        args.pid_file.write_text(str(os.getpid()), encoding="ascii")
        server.serve_forever()


if __name__ == "__main__":
    main()
