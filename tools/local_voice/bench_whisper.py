"""Compare one whisper-server configuration on a fixed WAV manifest."""

import argparse
import ctypes
from ctypes import wintypes
import io
import json
from pathlib import Path
import re
import statistics
import struct
import subprocess
import time
from urllib.error import URLError
from urllib.request import Request, urlopen
import wave


def tokens(text):
    return re.findall(r"[^\W_]+", text.lower().replace("ё", "е"))


def word_errors(expected, actual):
    row = list(range(len(actual) + 1))
    for i, ref in enumerate(expected, 1):
        next_row = [i]
        for j, heard in enumerate(actual, 1):
            next_row.append(min(row[j] + 1, next_row[-1] + 1, row[j - 1] + (ref != heard)))
        row = next_row
    return row[-1]


def wav16k(path):
    with wave.open(str(path), "rb") as src:
        rate, count = src.getframerate(), src.getnframes()
        if src.getnchannels() != 1 or src.getsampwidth() != 2 or not 0 < count <= 10 * rate:
            raise ValueError(f"{path} must be mono PCM16 with at most 10 seconds of audio")
        pcm = src.readframes(count)
    if rate != 16000:
        samples = struct.unpack(f"<{count}h", pcm)
        converted = []
        for i in range(count * 16000 // rate):
            lo, frac = divmod(i * rate, 16000)
            hi = min(lo + 1, count - 1)
            converted.append((samples[lo] * (16000 - frac) + samples[hi] * frac) // 16000)
        pcm = struct.pack(f"<{len(converted)}h", *converted)
    out = io.BytesIO()
    with wave.open(out, "wb") as dest:
        dest.setparams((1, 2, 16000, 0, "NONE", "not compressed"))
        dest.writeframes(pcm)
    return out.getvalue(), len(pcm) / 32000


def inference(url, wav, duration, context):
    boundary = b"oq-whisper-benchmark"
    fields = {"response_format": "json", "language": "ru", "temperature": "0.0"}
    if context:
        # Whisper has one encoder position per 20ms of PCM. Retain 1.28s
        # of padding and never shorten the context past the sample length.
        fields["audio_ctx"] = str(max(256, int(duration * 50 + 0.999) + 64))
    body = io.BytesIO()
    for key, value in fields.items():
        body.write(b"--" + boundary + b"\r\n")
        body.write(f'Content-Disposition: form-data; name="{key}"\r\n\r\n{value}\r\n'.encode())
    body.write(b"--" + boundary + b'\r\nContent-Disposition: form-data; name="file"; filename="sample.wav"\r\n')
    body.write(b"Content-Type: audio/wav\r\n\r\n" + wav + b"\r\n--" + boundary + b"--\r\n")
    request = Request(url + "/inference", body.getvalue(), headers={
        "Content-Type": f"multipart/form-data; boundary={boundary.decode()}",
    })
    start = time.perf_counter()
    with urlopen(request, timeout=40) as response:
        text = json.load(response)["text"].strip()
    return text, time.perf_counter() - start


def windows_usage(pid):
    if not hasattr(ctypes, "WinDLL"):
        return {}
    kernel = ctypes.WinDLL("kernel32", use_last_error=True)
    psapi = ctypes.WinDLL("psapi", use_last_error=True)
    kernel.OpenProcess.restype = wintypes.HANDLE
    kernel.GetProcessTimes.argtypes = [wintypes.HANDLE] + [ctypes.POINTER(wintypes.FILETIME)] * 4
    kernel.CloseHandle.argtypes = [wintypes.HANDLE]
    psapi.GetProcessMemoryInfo.argtypes = [wintypes.HANDLE, ctypes.c_void_p, wintypes.DWORD]

    class Counters(ctypes.Structure):
        _fields_ = [("size", wintypes.DWORD), ("faults", wintypes.DWORD)] + [
            ("peak_working_set", ctypes.c_size_t), ("rest", ctypes.c_size_t * 7),
        ]

    handle = kernel.OpenProcess(0x0400 | 0x0010, False, pid)
    if not handle:
        return {}
    try:
        result = {}
        counters = Counters()
        if psapi.GetProcessMemoryInfo(handle, ctypes.byref(counters), ctypes.sizeof(counters)):
            result["peak_mib"] = round(counters.peak_working_set / 1048576, 2)
        times = [wintypes.FILETIME() for _ in range(4)]
        if kernel.GetProcessTimes(handle, *(ctypes.byref(value) for value in times)):
            result["cpu_seconds"] = round(sum((t.dwHighDateTime << 32) | t.dwLowDateTime for t in times[2:]) / 1e7, 3)
        return result
    finally:
        kernel.CloseHandle(handle)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--server", required=True, type=Path)
    parser.add_argument("--model", required=True, type=Path)
    parser.add_argument("--manifest", required=True, type=Path, help="JSONL with path, text and group fields")
    parser.add_argument("--out", required=True, type=Path)
    parser.add_argument("--threads", type=int, default=4)
    parser.add_argument("--port", type=int, default=18891)
    parser.add_argument("--short-context", action="store_true")
    args = parser.parse_args()
    args.out.mkdir(parents=True, exist_ok=False)
    manifest = [json.loads(line) for line in args.manifest.read_text(encoding="utf-8-sig").splitlines() if line.strip()]
    if not manifest:
        raise ValueError("empty manifest")
    samples = []
    for item in manifest:
        start = time.perf_counter()
        wav, duration = wav16k(args.manifest.parent / item["path"])
        samples.append((item, wav, duration, time.perf_counter() - start))
    url = f"http://127.0.0.1:{args.port}"
    with (args.out / "server.log").open("wb") as log:
        start = time.perf_counter()
        proc = subprocess.Popen([
            str(args.server.resolve()), "--model", str(args.model.resolve()),
            "--threads", str(args.threads), "--language", "ru", "--host", "127.0.0.1", "--port", str(args.port),
        ], stdout=log, stderr=subprocess.STDOUT, creationflags=getattr(subprocess, "CREATE_NO_WINDOW", 0))
        try:
            while True:
                if proc.poll() is not None or time.perf_counter() - start > 30:
                    raise RuntimeError("whisper-server did not become ready; see server.log")
                try:
                    with urlopen(url + "/", timeout=1) as res:
                        if res.status == 200:
                            break
                except URLError:
                    time.sleep(0.025)
            ready = time.perf_counter() - start
            health = []
            for _ in range(5):
                started = time.perf_counter()
                with urlopen(url + "/", timeout=5) as res:
                    res.read()
                health.append(time.perf_counter() - started)
            first = inference(url, samples[0][1], samples[0][2], args.short_context)[1]
            results = []
            for item, wav, duration, prep in samples:
                heard, elapsed = inference(url, wav, duration, args.short_context)
                expected = tokens(item["text"])
                results.append({**item, "heard": heard, "audio_s": duration, "wav_prep_s": prep,
                                "elapsed_s": elapsed, "reference_words": len(expected),
                                "word_errors": word_errors(expected, tokens(heard))})
            summary = {"model": args.model.name, "threads": args.threads, "short_context": args.short_context,
                       "ready_s": ready, "first_inference_s": first, "health_http_median_s": statistics.median(health),
                       "warm_median_s": statistics.median(item["elapsed_s"] for item in results),
                       **windows_usage(proc.pid), "samples": results}
            (args.out / "results.json").write_text(json.dumps(summary, indent=2, ensure_ascii=False), encoding="utf-8")
            print(json.dumps({k: v for k, v in summary.items() if k != "samples"}, ensure_ascii=False), flush=True)
        finally:
            proc.terminate()
            proc.wait(timeout=10)


if __name__ == "__main__":
    main()
