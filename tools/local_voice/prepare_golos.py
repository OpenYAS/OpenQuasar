"""Select a small repeatable Russian-speech set from licensed local Golos shards."""

import argparse
import hashlib
import io
import json
from pathlib import Path
import re
import wave

import pyarrow.parquet as parquet


def select(shard, group, out):
    commands = re.compile(r"^(включи|выключи|поставь|установи|скажи|покажи|напомни|сколько)\b", re.I)
    selected = []
    seen = set()
    row = 0
    for batch in parquet.ParquetFile(shard).iter_batches(batch_size=128, columns=["audio", "transcription"]):
        for sample in batch.to_pylist():
            index = row
            row += 1
            text = sample["transcription"].strip()
            normalized = text.lower().replace("ё", "е")
            if normalized in seen or not commands.match(normalized):
                continue
            audio = sample["audio"]
            raw = audio["bytes"]
            if not raw or raw[:4] != b"RIFF":
                continue
            with wave.open(io.BytesIO(raw), "rb") as wav:
                seconds = wav.getnframes() / wav.getframerate()
                if not 0.6 <= seconds <= 5 or wav.getnchannels() != 1 or wav.getsampwidth() != 2:
                    continue
            name = f"{group}-{index:05}.wav"
            (out / name).write_bytes(raw)
            selected.append({"path": name, "text": text, "group": group, "row": index,
                             "shard": shard.name, "source": audio["path"], "sha256": hashlib.sha256(raw).hexdigest()})
            seen.add(normalized)
            if len(selected) == 3:
                return selected
    raise ValueError(f"{shard} has fewer than three suitable commands")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--crowd", required=True, type=Path)
    parser.add_argument("--farfield", required=True, type=Path)
    parser.add_argument("--out", required=True, type=Path)
    parser.add_argument("--synthetic", type=Path, help="optional Stage 13 input fixture directory")
    args = parser.parse_args()
    args.out.mkdir(parents=True, exist_ok=False)
    rows = []
    if args.synthetic:
        phrases = {"clock": "Который час?", "timer": "Поставь таймер на десять секунд.",
                   "shopping": "Добавь молоко в список покупок.", "calc": "Сколько будет два плюс два?", "repeat": "Повтори."}
        for name, text in phrases.items():
            file = f"{name}.wav"
            raw = (args.synthetic / file).read_bytes()
            (args.out / file).write_bytes(raw)
            rows.append({"path": file, "text": text, "group": "synthetic", "sha256": hashlib.sha256(raw).hexdigest()})
    rows += select(args.crowd, "crowd", args.out)
    rows += select(args.farfield, "farfield", args.out)
    (args.out / "manifest.jsonl").write_text(
        "".join(json.dumps(row, ensure_ascii=False) + "\n" for row in rows), encoding="utf-8"
    )


if __name__ == "__main__":
    main()
