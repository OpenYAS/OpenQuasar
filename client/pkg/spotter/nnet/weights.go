package nnet

import "math"

var embeddedAlisaOQMW []byte

// NewAlisaModel returns nil when the optional private build supplied no embedded model.
func NewAlisaModel() *AcousticModel {
	if len(embeddedAlisaOQMW) == 0 {
		return nil
	}
	m, err := NewMixConvAcousticModel(embeddedAlisaOQMW, ModelMetadata{
		Kind:        ModelKindTrained,
		Keyword:     "alisa",
		Description: "Trained causal dilated MixConvNet INT8 neural wake-word model (40KB)",
	})
	if err != nil {
		panic("nnet: corrupted embedded alisa.oqmw: " + err.Error())
	}
	return m
}

// NewYandexModel создает модель с эвристически подобранными коэффициентами для «Яндекс» (OQ-A30).
func NewYandexModel() *AcousticModel {
	const (
		inDim    = 40
		rank     = 16
		memDepth = 8
		outDim   = 2
	)

	featW := make([]float32, inDim*rank)
	timeW := make([]float32, memDepth*rank)
	bias := make([]float32, rank)

	for r := 0; r < rank; r++ {
		bias[r] = 0.0
		for d := 0; d < inDim; d++ {
			var w float32 = -0.05
			if r < 8 && d >= 8 && d <= 22 {
				w = 0.30 // Форманта /ja/, /e/
			} else if r >= 8 && d >= 24 && d <= 38 {
				w = 0.40 // Согласные /k/, /s/
			}
			featW[r*inDim+d] = w
		}

		for tau := 0; tau < memDepth; tau++ {
			timeW[tau*rank+r] = float32(math.Exp(-float64(tau)*0.25)) * 0.3
		}
	}

	denseW := make([]float32, rank*outDim)
	denseB := make([]float32, outDim)

	denseB[0] = 0.5
	denseB[1] = -1.5

	for r := 0; r < rank; r++ {
		denseW[0*rank+r] = 0.03
		denseW[1*rank+r] = 0.08
	}

	svdf := NewSVDFLayer(inDim, rank, memDepth, featW, timeW, bias)
	dense := NewDenseLayer(rank, outDim, denseW, denseB)
	return NewAcousticModelWithMeta(svdf, dense, 1, ModelMetadata{
		Kind:        ModelKindHeuristic,
		Keyword:     "yandex",
		Description: "Heuristic formant/energy band weights for Yandex wake-word",
	})
}
