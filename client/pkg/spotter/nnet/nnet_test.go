package nnet

import (
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"testing"

	"openquasar/client/pkg/spotter/internal/testmodel"
)

func TestSVDFLayer_Forward(t *testing.T) {
	inDim := 4
	rank := 2
	memDepth := 3

	featW := []float32{1, 0, 0, 1, 0, 1, 1, 0}
	timeW := []float32{1, 1, 0.5, 0.5, 0.25, 0.25}
	bias := []float32{0.1, 0.2}

	svdf := NewSVDFLayer(inDim, rank, memDepth, featW, timeW, bias)
	input := []float32{1.0, 2.0, 3.0, 4.0}
	out := make([]float32, rank)

	svdf.Forward(input, out)
	if len(out) != rank {
		t.Fatalf("expected out len %d, got %d", rank, len(out))
	}
	if out[0] <= 0 || out[1] <= 0 {
		t.Errorf("expected positive activations after ReLU")
	}
}

func TestSoftmax(t *testing.T) {
	input := []float32{1.0, 2.0, 3.0}
	out := make([]float32, 3)
	ComputeSoftmax(input, out)

	var sum float32
	for _, v := range out {
		sum += v
	}
	if math.Abs(float64(sum-1.0)) > 1e-5 {
		t.Errorf("expected softmax sum to be ~1.0, got %f", sum)
	}
	if out[2] <= out[1] || out[1] <= out[0] {
		t.Errorf("expected monotonic softmax output: %v", out)
	}
}

func TestAcousticModels_ZeroAllocs(t *testing.T) {
	alisa := newSyntheticModel(t)
	yandex := NewYandexModel()

	input := make([]float32, 40)
	for i := range input {
		input[i] = float32(i) * 0.1
	}

	allocsAlisa := testing.AllocsPerRun(100, func() {
		_ = alisa.Predict(input)
	})
	if allocsAlisa != 0 {
		t.Errorf("expected 0 allocs for alisa.Predict, got %f", allocsAlisa)
	}

	allocsYandex := testing.AllocsPerRun(100, func() {
		_ = yandex.Predict(input)
	})
	if allocsYandex != 0 {
		t.Errorf("expected 0 allocs for yandex.Predict, got %f", allocsYandex)
	}
}

func TestModelMetadata_Classification(t *testing.T) {
	alisa := newSyntheticModel(t)
	meta := alisa.Metadata()
	if meta.Kind != ModelKindTrained {
		t.Errorf("expected ModelKindTrained for Alisa, got %s", meta.Kind)
	}
	if meta.Keyword != "alisa" {
		t.Errorf("expected keyword alisa, got %s", meta.Keyword)
	}

	yandex := NewYandexModel()
	metaY := yandex.Metadata()
	if metaY.Kind != ModelKindHeuristic {
		t.Errorf("expected ModelKindHeuristic for Yandex, got %s", metaY.Kind)
	}
}

func TestResetClearsTemporalMemory(t *testing.T) {
	// Verify MixConvNet Reset clears streaming ring buffers
	m := newSyntheticModel(t)
	input := make([]float32, 40)
	for i := range input {
		input[i] = float32(i + 1)
	}
	m.Predict(input)
	m.Reset()
	for _, v := range m.mix.stemRing {
		if v != 0 {
			t.Fatal("previous stream retained in stemRing")
		}
	}
	if got, want := m.Predict(input), newSyntheticModel(t).Predict(input); got != want {
		t.Fatalf("first posterior after reset: got %g want %g", got, want)
	}

	// Verify SVDF Reset clears memory
	ym := NewYandexModel()
	ym.Predict(input)
	ym.Reset()
	for _, row := range ym.svdf.memory {
		for _, value := range row {
			if value != 0 {
				t.Fatal("previous stream retained in svdf model")
			}
		}
	}
	if got, want := ym.Predict(input), NewYandexModel().Predict(input); got != want {
		t.Fatalf("first yandex posterior after reset: got %g want %g", got, want)
	}
}

func TestMixConv_InvalidOQMWReturnsError(t *testing.T) {
	if _, err := ParseOQMW([]byte("NOT_OQMW")); err == nil {
		t.Fatal("expected error for invalid header")
	}
	if _, err := LoadOQMWModel("nonexistent-model-file.oqmw", ModelMetadata{}); err == nil {
		t.Fatal("expected error for missing file")
	}
	if _, err := LoadOQMWModel(t.TempDir(), ModelMetadata{}); err == nil {
		t.Fatal("expected error when model path is a directory")
	}
}

func TestMixConv_OQMWLoaderSecurityAndBounds(t *testing.T) {
	cloneEmbedded := func() []byte {
		return testmodel.Bytes()
	}

	t.Run("incompatible_version_and_dtype", func(t *testing.T) {
		badVer := cloneEmbedded()
		binary.LittleEndian.PutUint16(badVer[4:6], 2)
		if _, err := ParseOQMW(badVer); err == nil {
			t.Fatal("expected error on incompatible format version")
		}
		badDType := cloneEmbedded()
		binary.LittleEndian.PutUint16(badDType[6:8], 9)
		if _, err := ParseOQMW(badDType); err == nil {
			t.Fatal("expected error on unsupported dtype")
		}
	})

	t.Run("invalid_and_excessive_dimensions", func(t *testing.T) {
		badIn := cloneEmbedded()
		binary.LittleEndian.PutUint16(badIn[8:10], 128)
		if _, err := ParseOQMW(badIn); err == nil {
			t.Fatal("expected error on unsupported input bins")
		}
		hugeBlocks := cloneEmbedded()
		hugeBlocks[12] = 250 // > maxOQMWBlocks
		if _, err := ParseOQMW(hugeBlocks); err == nil {
			t.Fatal("expected error on excessive block count")
		}
		hugePool := cloneEmbedded()
		hugePool[13] = 250 // > maxOQMWPoolWin
		if _, err := ParseOQMW(hugePool); err == nil {
			t.Fatal("expected error on excessive pool window")
		}
		hugeKernel := cloneEmbedded()
		hugeKernel[16] = 250 // k2 > maxOQMWKernel
		if _, err := ParseOQMW(hugeKernel); err == nil {
			t.Fatal("expected error on excessive branch kernel")
		}
		hugeDilation := cloneEmbedded()
		hugeDilation[17] = 250 // dilation > maxOQMWDilation
		if _, err := ParseOQMW(hugeDilation); err == nil {
			t.Fatal("expected error on excessive dilation")
		}
	})

	t.Run("truncated_and_trailing_bytes", func(t *testing.T) {
		data := testmodel.Bytes()
		trunc := data[:len(data)-1]
		if _, err := ParseOQMW(trunc); err == nil {
			t.Fatal("expected error on truncated model")
		}
		trailing := append(cloneEmbedded(), 0x00)
		if _, err := ParseOQMW(trailing); err == nil {
			t.Fatal("expected error on trailing bytes")
		}
	})

	t.Run("nan_and_inf_rejected", func(t *testing.T) {
		// Stem scale offset sits right after 17-byte header + 5-byte dilations = 22.
		nanScale := cloneEmbedded()
		binary.LittleEndian.PutUint32(nanScale[22:26], math.Float32bits(float32(math.NaN())))
		if _, err := ParseOQMW(nanScale); err == nil {
			t.Fatal("expected error on NaN scale")
		}
		infScale := cloneEmbedded()
		binary.LittleEndian.PutUint32(infScale[22:26], math.Float32bits(float32(math.Inf(1))))
		if _, err := ParseOQMW(infScale); err == nil {
			t.Fatal("expected error on +Inf scale")
		}
		overflowScale := cloneEmbedded()
		binary.LittleEndian.PutUint32(overflowScale[22:26], math.Float32bits(float32(1e38)))
		if _, err := ParseOQMW(overflowScale); err == nil {
			t.Fatal("expected error when quantized scale * 128 overflows float32")
		}
		// Final 4 bytes hold headBias float32.
		nanBias := cloneEmbedded()
		binary.LittleEndian.PutUint32(nanBias[len(nanBias)-4:], math.Float32bits(float32(math.NaN())))
		if _, err := ParseOQMW(nanBias); err == nil {
			t.Fatal("expected error on NaN head bias")
		}
	})

	t.Run("oversized_file_rejected", func(t *testing.T) {
		bigPath := filepath.Join(t.TempDir(), "oversized.oqmw")
		f, err := os.Create(bigPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(maxOQMWFileBytes + 16); err != nil {
			f.Close()
			t.Fatal(err)
		}
		f.Close()
		if _, err := LoadOQMWModel(bigPath, ModelMetadata{}); err == nil {
			t.Fatal("expected oversized OQMW file to be rejected before full read")
		}
	})

	t.Run("predict_guards_non_finite_input", func(t *testing.T) {
		m := newSyntheticModel(t)
		badInput := make([]float32, 40)
		badInput[0] = float32(math.NaN())
		badInput[1] = float32(math.Inf(1))
		badInput[2] = float32(math.Inf(-1))
		p1 := m.Predict(badInput)
		if math.IsNaN(float64(p1)) || math.IsInf(float64(p1), 0) {
			t.Fatalf("Predict returned non-finite score %g", p1)
		}
		okInput := make([]float32, 40)
		for i := range okInput {
			okInput[i] = 15.0
		}
		p2 := m.Predict(okInput)
		if math.IsNaN(float64(p2)) || math.IsInf(float64(p2), 0) {
			t.Fatalf("subsequent Predict poisoned after non-finite input: %g", p2)
		}
	})
}

func newSyntheticModel(t *testing.T) *AcousticModel {
	t.Helper()
	model, err := NewMixConvAcousticModel(testmodel.Bytes(), ModelMetadata{Kind: ModelKindTrained, Keyword: "alisa"})
	if err != nil {
		t.Fatal(err)
	}
	return model
}
