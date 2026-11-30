package nnet

import "time"

// ModelKind определяет происхождение весов модели (эвристические вручную заданные или обученные через ML).
type ModelKind string

const (
	ModelKindHeuristic ModelKind = "heuristic"
	ModelKindTrained   ModelKind = "trained"
)

// ModelMetadata содержит достоверное описание происхождения модели (OQ-A30).
type ModelMetadata struct {
	Kind        ModelKind `json:"kind"`
	Keyword     string    `json:"keyword"`
	Description string    `json:"description"`
}

// AcousticModel объединяет нейросетевую (MixConvNet / SVDF) и классификационную часть модели.
type AcousticModel struct {
	metadata     ModelMetadata
	mix          *MixConvNet
	svdf         *SVDFLayer
	dense        *DenseLayer
	svdfOut      []float32
	denseOut     []float32
	probs        []float32
	keywordIndex int
}

func NewAcousticModelWithMeta(svdf *SVDFLayer, dense *DenseLayer, keywordIndex int, meta ModelMetadata) *AcousticModel {
	return &AcousticModel{
		metadata:     meta,
		svdf:         svdf,
		dense:        dense,
		svdfOut:      make([]float32, svdf.Rank),
		denseOut:     make([]float32, dense.OutDim),
		probs:        make([]float32, dense.OutDim),
		keywordIndex: keywordIndex,
	}
}

// Metadata возвращает информацию о происхождении модели (эвристическая или реально обученная).
func (m *AcousticModel) Metadata() ModelMetadata {
	return m.metadata
}

// ExpectsRawMel reports true when the underlying acoustic model operates directly on
// clamped raw 40-bin Log-Mel energies rather than CMN-subtracted frames.
func (m *AcousticModel) ExpectsRawMel() bool {
	return m.mix != nil
}

// Reset discards temporal activations when capture loses continuity.
func (m *AcousticModel) Reset() {
	if m.mix != nil {
		m.mix.Reset()
		return
	}
	if m.svdf != nil {
		for _, frame := range m.svdf.memory {
			clear(frame)
		}
		m.svdf.memHead = 0
	}
}

// Predict выполняет прямой проход кадра Log-Mel энергий и возвращает вероятность ключевого слова.
// Zero-allocation: 0 байт выделений в куче.
func (m *AcousticModel) Predict(logMel []float32) float32 {
	if m.mix != nil {
		return m.mix.Predict(logMel)
	}
	m.svdf.Forward(logMel, m.svdfOut)
	m.dense.Forward(m.svdfOut, m.denseOut)
	ComputeSoftmax(m.denseOut, m.probs)

	if m.keywordIndex >= 0 && m.keywordIndex < len(m.probs) {
		return m.probs[m.keywordIndex]
	}
	return 0.0
}

// EvaluationMetrics фиксирует показатели качества работы модели споттера (OQ-A30).
type EvaluationMetrics struct {
	TotalFrames      int           `json:"total_frames"`
	TotalDuration    time.Duration `json:"total_duration"`
	Detections       int           `json:"detections"`
	FalseAcceptsHour float64       `json:"false_accepts_per_hour"`
	AverageLatency   time.Duration `json:"average_latency"`
}
