"""Measure local incremental Vosk recognition without executing partial text."""

import argparse
import io
import json
import os
from pathlib import Path
import statistics
import time
import wave

from vosk import KaldiRecognizer, Model, SetLogLevel

from bench_whisper import tokens, wav16k, windows_usage, word_errors


def load_grammar_json(path):
    if not path:
        return None
    phrases = json.loads(Path(path).read_text(encoding="utf-8-sig"))
    if not isinstance(phrases, list) or not phrases:
        raise ValueError("grammar file must contain a non-empty JSON phrase list")
    return json.dumps([str(p).strip().lower() for p in phrases if str(p).strip()], ensure_ascii=False)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--model", required=True, type=Path)
    parser.add_argument("--manifest", required=True, type=Path)
    parser.add_argument("--out", required=True, type=Path)
    parser.add_argument("--grammar-file", type=Path)
    args = parser.parse_args()
    grammar_json = load_grammar_json(args.grammar_file)
    rows = [json.loads(line) for line in args.manifest.read_text(encoding="utf-8-sig").splitlines() if line.strip()]
    SetLogLevel(-1)
    start = time.perf_counter()
    model = Model(str(args.model))
    load = time.perf_counter() - start
    results = []
    for row in rows:
        raw, duration = wav16k(args.manifest.parent / row["path"])
        decoder = KaldiRecognizer(model, 16000, grammar_json) if grammar_json else KaldiRecognizer(model, 16000)
        final_segments = []
        last_partial = ""
        partial_changes = 0
        with wave.open(io.BytesIO(raw), "rb") as wav:
            start = time.perf_counter()
            while pcm := wav.readframes(320):
                if decoder.AcceptWaveform(pcm):
                    final_segments.append(json.loads(decoder.Result())["text"])
                else:
                    partial = json.loads(decoder.PartialResult())["partial"]
                    if partial and partial != last_partial:
                        partial_changes += 1
                    last_partial = partial
            final_start = time.perf_counter()
            final_segments.append(json.loads(decoder.FinalResult())["text"])
            final_end = time.perf_counter()
        text = " ".join(filter(None, final_segments))
        expected = tokens(row["text"])
        results.append({**row, "heard": text, "audio_s": duration, "feed_s": final_start - start,
                        "final_s": final_end - final_start, "partial_changes": partial_changes,
                        "reference_words": len(expected), "word_errors": word_errors(expected, tokens(text))})
    total_ref = sum(r["reference_words"] for r in results)
    total_err = sum(r["word_errors"] for r in results)
    summary = {"load_s": load, "grammar_enabled": bool(grammar_json),
               "samples_total": len(results), "total_ref_words": total_ref, "total_word_errors": total_err,
               "wer_pct": round(100.0 * total_err / total_ref, 2) if total_ref else 0.0,
               "feed_median_s": statistics.median(r["feed_s"] for r in results),
               "final_median_s": statistics.median(r["final_s"] for r in results),
               **windows_usage(os.getpid()), "samples": results}
    with args.out.open("x", encoding="utf-8") as report:
        json.dump(summary, report, indent=2, ensure_ascii=False)
    print(json.dumps({k: v for k, v in summary.items() if k != "samples"}))


if __name__ == "__main__":
    main()
