# Обучение своей модели OQMW

Этот рецепт сохраняет публичную реализацию MixConvNet и DSP OpenQuasar. Модели, речевой корпус и автоматические загрузчики исходных записей в комплект не входят.

1. Подготовьте разрешённые моно WAV 16 кГц. Для каждой цели заведите `train_pos_synthetic`, `train_neg_hard`, `train_neg_speech`, `train_noise`, `val_pos_synthetic`, `val_neg_hard`, `val_neg_speech`. Имена положительных каталогов приняты из рецепта и идентифицируют входную группу. Делите train, validation и отдельный тест по дикторам и сессиям. Рецепт ожидает минимум 2 000 пригодных положительных клипов.
2. Для Python 3.14 подготовьте отдельное окружение с PyTorch, NumPy и SoundFile. Конфигурация Cycle 1 использовала PyTorch 2.14.1+cu130. Go экспортирует коэффициенты исходного DSP.
3. Запустите рецепт явно со своим каталогом и выходом. Калибруйте порог на validation, проверяя ложные активации на непрерывной речи и recall на отдельной реальной речи.

```bash
go run ./tools/spotter-training/eval_go -mode weights -out /work/dsp_weights.bin
python tools/spotter-training/train_mixconv.py \
  --data-root /work/corpus --out-dir /work/model --dsp-weights /work/dsp_weights.bin \
  --steps 2000 --batch-size 64 --seed 20261126 --cal-shift 0
```

Результат — checkpoint, OQMW v1 и JSON с параметрами и SHA‑256. Сохраните версии данных, условия использования, файлы разделения и независимые метрики. Этот рецепт не определяет качество или права на распространяемые веса. [Подключение через model_path](../../docs/wakeword-integration.md).
