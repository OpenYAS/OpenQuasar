# Production E2E Audio Fixture Attribution

These Russian speech test fixtures were synthesized locally using **Piper TTS** with the `ru_RU-dmitri-medium` neural voice model and normalized to 16 kHz mono 16-bit PCM WAV (`S16_LE`):

- **Model source**: `rhasspy/piper-voices` (`ru/ru_RU/dmitri/medium`), license `MIT`
- **HuggingFace commit revision**: `5ec43b186ef915a195d3ddbcfd9916e76c503c3f` (`2026-11-24T22:33:26Z`)
- **Model files SHA-256**:
  - `ru_RU-dmitri-medium.onnx`: `9ED9941BAC7373F2EC1BE36627E0E71A349A59CA5522D4363FD50701DB05193A`
  - `ru_RU-dmitri-medium.onnx.json`: `C3741C9C1558FC38E902FD80D39155C32A7D019D7D17E3A43EAC66B7BD3FBE09`
- **Training dataset (`MODEL_CARD`)**: `https://github.com/OHF-Voice/voice-datasets` (`CC0`)
- **Base checkpoint (`MODEL_CARD`)**: U.S. English `hifi_tts_92` (Cori Samuel, NVIDIA Hi-Fi Multi-Speaker English TTS / OpenSLR SLR109, `CC-BY-4.0`)
- **Synthesis runtime**: `piper-tts` v1.8.0 (`http://github.com/OHF-voice/piper1-gpl`, `GPL-3.0-or-later` CLI/runtime; synthesized WAV outputs are test fixtures, not source derivatives of the runtime binary)

Synthesized fixtures (16 kHz mono `S16_LE` WAV):
- `phrase_time.wav` (`"Сколько сейчас времени?"`) — `SHA-256: AF6B0BC10EF1A0117D1D6CAA9A90BA18B5530D63B9561BD67167BB9E87A85B24`
- `phrase_weather.wav` (`"Какая сегодня погода?"`) — `SHA-256: 069341F20E9FAD466F02DA28D950C2E728821CC62BD3AF825136CCC334931A5A`
- `phrase_joke.wav` (`"Расскажи анекдот."`) — `SHA-256: 03A0EC216A1BA32768B7600BAC82513D7DC8DB3FFF00B52BAE4E54D9D9B9C5D9`
- `phrase_gravity.wav` (`"Что такое гравитация?"`) — `SHA-256: A230A273B1365CFEA9EE73CCBEBDC53A9365F9C38C8B58EC6D008996EC2007C3`
- `phrase_math.wav` (`"Сколько будет дважды два?"`) — `SHA-256: 7B8861DD12189F29AF1B3F91A87787B6C6679290C1EB63ECC013265D590C281D`
