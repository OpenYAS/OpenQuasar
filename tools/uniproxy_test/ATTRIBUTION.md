# UniProxy Tool Audio Fixture Attribution

`skolko_vremeni.mp3` (`"Сколько сейчас времени?"`, 24 kHz mono MP3 encoded via `libmp3lame`) was synthesized locally using **Piper TTS** with the `ru_RU-dmitri-medium` neural voice model:

- **Fixture SHA-256**: `63C2910D2925BCB8CF381EE7CBCCDDF789F7C5743882F9A3F3DCE99BC019CAB5`
- **Model source**: `rhasspy/piper-voices` (`ru/ru_RU/dmitri/medium`), license `MIT`
- **HuggingFace commit revision**: `5ec43b186ef915a195d3ddbcfd9916e76c503c3f` (`2026-11-24T22:33:26Z`)
- **Model files SHA-256**:
  - `ru_RU-dmitri-medium.onnx`: `9ED9941BAC7373F2EC1BE36627E0E71A349A59CA5522D4363FD50701DB05193A`
  - `ru_RU-dmitri-medium.onnx.json`: `C3741C9C1558FC38E902FD80D39155C32A7D019D7D17E3A43EAC66B7BD3FBE09`
- **Training dataset (`MODEL_CARD`)**: `https://github.com/OHF-Voice/voice-datasets` (`CC0`)
- **Base checkpoint (`MODEL_CARD`)**: U.S. English `hifi_tts_92` (Cori Samuel, NVIDIA Hi-Fi Multi-Speaker English TTS / OpenSLR SLR109, `CC-BY-4.0`)
- **Synthesis runtime**: `piper-tts` v1.8.0 (`http://github.com/OHF-voice/piper1-gpl`, `GPL-3.0-or-later` CLI/runtime; synthesized MP3 output is a test fixture, not a source derivative of the runtime binary)
