"""Loopback WAV adapter for a single preloaded Piper voice."""

import argparse
import io
import json
import os
import wave
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path

from piper import PiperVoice, SynthesisConfig

PHRASES = {
    "clock": "Который час?",
    "timer": "Поставь таймер на десять секунд.",
    "shopping": "Добавь молоко в список покупок.",
    "calc": "Сколько будет два плюс два?",
    "repeat": "Повтори.",
}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--model", required=True, type=Path)
    parser.add_argument("--port", required=True, type=int)
    parser.add_argument("--pid-file", required=True, type=Path)
    parser.add_argument("--prepare-inputs", type=Path)
    args = parser.parse_args()
    voice = PiperVoice.load(args.model)
    voice_name = args.model.stem

    def synthesize(text, speed=1):
        out = io.BytesIO()
        with wave.open(out, "wb") as wav:
            voice.synthesize_wav(text, wav, SynthesisConfig(length_scale=1 / speed))
        return out.getvalue()

    if args.prepare_inputs is not None:
        args.prepare_inputs.mkdir(parents=True, exist_ok=False)
        for name, phrase in PHRASES.items():
            (args.prepare_inputs / f"{name}.wav").write_bytes(synthesize(phrase))

    class Handler(BaseHTTPRequestHandler):
        def do_GET(self):
            self.send_response(200 if self.path == "/health" else 404)
            self.end_headers()

        def do_POST(self):
            if self.path != "/v1/audio/speech":
                self.send_error(404)
                return
            self.connection.settimeout(5)
            try:
                size = int(self.headers.get("Content-Length", 0))
                if not 0 < size <= 16384:
                    self.send_error(413)
                    return
                request = json.loads(self.rfile.read(size))
                text = request["input"]
                speed = float(request.get("speed", 1))
                if (
                    request.get("model") != "piper"
                    or request.get("voice") != voice_name
                    or request.get("response_format") != "wav"
                    or not isinstance(text, str)
                    or not 0 < len(text.strip()) <= 3000
                    or not 0.25 <= speed <= 4
                ):
                    self.send_error(400)
                    return
            except (OSError, ValueError, TypeError, KeyError):
                self.send_error(400)
                return
            try:
                wav = synthesize(text, speed)
                self.send_response(200)
                self.send_header("Content-Type", "audio/wav")
                self.send_header("Content-Length", str(len(wav)))
                self.end_headers()
                self.wfile.write(wav)
            except (BrokenPipeError, ConnectionResetError):
                pass

    with HTTPServer(("127.0.0.1", args.port), Handler) as server:
        args.pid_file.write_text(str(os.getpid()), encoding="ascii")
        server.serve_forever()


if __name__ == "__main__":
    main()
