package audiowav

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"testing"
	"testing/iotest"
)

func TestAECFFT256_RoundTripAndZeroAlloc(t *testing.T) {
	fft := newAECFFT256()
	var in, out [aecFFTSize]float32
	var spec [aecNumBins]complex64
	for i := range in {
		in[i] = float32(1000*math.Sin(0.19*float64(i)) + 400*math.Cos(0.73*float64(i)))
	}
	fft.forward(&in, &spec)
	fft.inverse(&spec, &out)
	for i := range in {
		if diff := math.Abs(float64(out[i] - in[i])); diff > 0.05 {
			t.Fatalf("FFT256 roundtrip sample %d: got=%.4f want=%.4f diff=%.4f", i, out[i], in[i], diff)
		}
	}

	if allocs := testing.AllocsPerRun(50, func() {
		fft.forward(&in, &spec)
		fft.inverse(&spec, &out)
	}); allocs != 0 {
		t.Fatalf("FFT256 roundtrip allocated %.1f times", allocs)
	}
}

func TestAECProcessor_StationLiteEchoERLEAndDoubleTalk(t *testing.T) {
	proc := NewAECProcessor()
	const total = 16000 * 3 // 3 seconds @ 16 kHz

	// Multi-component playback signal (music + voice-like harmonics).
	ref := make([]float32, total)
	for n := 0; n < total; n++ {
		tf := float64(n) / 16000.0
		ref[n] = float32(7000 * (0.45*math.Sin(2*math.Pi*220*tf) + 0.35*math.Sin(2*math.Pi*610*tf) + 0.25*math.Sin(2*math.Pi*1450*tf)))
	}

	// Simulate Station Lite acoustic path: ~32.5 ms lag (520 samples @ 16 kHz) + multi-tap room IR.
	irDelay := 520
	irTaps := []struct {
		off  int
		gain float32
	}{
		{0, 0.48},
		{19, -0.22},
		{57, 0.14},
		{131, -0.08},
		{240, 0.04},
	}

	mic := make([]float32, total)
	near := make([]float32, total)
	for n := 0; n < total; n++ {
		var echo float32
		for _, tap := range irTaps {
			srcIdx := n - irDelay - tap.off
			if srcIdx >= 0 {
				echo += tap.gain * ref[srcIdx]
			}
		}
		// Double-talk near-end user speech in last 0.8s.
		if n >= 16000*2 && n < 16000*2+12800 {
			tf := float64(n) / 16000.0
			near[n] = float32(3200 * (0.6*math.Sin(2*math.Pi*330*tf) + 0.4*math.Sin(2*math.Pi*880*tf)))
		}
		mic[n] = echo + near[n]
	}

	out := make([]float32, total)
	var micB, refB, outB [aecBlockSamples]float32
	for off := 0; off+aecBlockSamples <= total; off += aecBlockSamples {
		copy(micB[:], mic[off:])
		copy(refB[:], ref[off:])
		proc.ProcessBlock(micB[:], refB[:], outB[:])
		copy(out[off:], outB[:])
	}

	// Measure ERLE on converged playback-only window [1.2s .. 1.9s].
	var echoInSq, echoOutSq float64
	for n := int(1.2 * 16000); n < int(1.9*16000); n++ {
		echoInSq += float64(mic[n]) * float64(mic[n])
		echoOutSq += float64(out[n]) * float64(out[n])
	}
	erleDB := 10 * math.Log10(echoInSq/max(echoOutSq, 1.0))
	t.Logf("Converged Station-Lite simulated IR (32.5ms+tail) ERLE=%.2f dB", erleDB)
	if erleDB < 12.0 {
		t.Fatalf("expected ERLE >= 12 dB after convergence, got %.2f dB", erleDB)
	}

	// Measure near-end energy preservation during double-talk [2.1s .. 2.7s].
	var nearSq, dtErrSq float64
	for n := int(2.1 * 16000); n < int(2.7*16000); n++ {
		nearSq += float64(near[n]) * float64(near[n])
		d := float64(out[n] - near[n])
		dtErrSq += d * d
	}
	dtSNR := 10 * math.Log10(nearSq/max(dtErrSq, 1.0))
	t.Logf("Double-talk near-end SNR=%.2f dB", dtSNR)
	if dtSNR < 6.0 {
		t.Fatalf("double-talk corrupted near-end speech: SNR=%.2f dB", dtSNR)
	}

	if allocs := testing.AllocsPerRun(50, func() {
		proc.ProcessBlock(micB[:], refB[:], outB[:])
	}); allocs != 0 {
		t.Fatalf("ProcessBlock allocated %.1f times", allocs)
	}
}

func TestAECProcessor_SilenceBypassNoDistortion(t *testing.T) {
	proc := NewAECProcessor()
	var mic, ref, out [aecBlockSamples]float32
	for i := range mic {
		mic[i] = float32(2500 * math.Sin(0.3*float64(i)))
	}
	proc.ProcessBlock(mic[:], ref[:], out[:])
	for i := range out {
		if out[i] != mic[i] {
			t.Fatalf("silence bypass modified mic[%d]: got=%.2f want=%.2f", i, out[i], mic[i])
		}
	}
}

func TestAECReader_6ChDecimationAntiAliasingAndChunkSplit(t *testing.T) {
	// Feed 48 kHz 6ch stream (4 mics with 10 kHz tone -> above 8 kHz Nyquist of 16 kHz output,
	// plus 500 Hz in-band speech tone). Anti-aliasing FIR must strongly attenuate 10 kHz alias!
	const n48 = 48000 / 2 // 0.5 s @ 48 kHz
	raw := make([]byte, n48*12)
	for i := 0; i < n48; i++ {
		t48 := float64(i) / 48000.0
		inBand := 3000 * math.Sin(2*math.Pi*500*t48)
		aliasTone := 10000 * math.Sin(2*math.Pi*10000*t48) // would fold to 6 kHz without AA!
		m := int16(inBand + aliasTone)
		for ch := 0; ch < 4; ch++ {
			binary.LittleEndian.PutUint16(raw[i*12+ch*2:], uint16(m))
		}
	}

	rFull, err := NewAECReader(io.NopCloser(bytes.NewReader(raw)), 48000, 6, []int{0, 1, 2, 3}, []int{4, 5})
	if err != nil {
		t.Fatal(err)
	}
	gotFull, err := io.ReadAll(rFull)
	if err != nil {
		t.Fatal(err)
	}
	if len(gotFull) < 12000 {
		t.Fatalf("expected ~16kHz output bytes, got %d", len(gotFull))
	}

	// Verify 6 kHz alias amplitude vs 500 Hz in-band amplitude in the second half of output.
	n16 := len(gotFull) / 2
	start := n16 / 2
	var re500, im500, re6k, im6k float64
	for i := start; i < n16; i++ {
		s := float64(int16(binary.LittleEndian.Uint16(gotFull[i*2:])))
		t16 := float64(i) / 16000.0
		re500 += s * math.Cos(2*math.Pi*500*t16)
		im500 += s * math.Sin(2*math.Pi*500*t16)
		re6k += s * math.Cos(2*math.Pi*6000*t16)
		im6k += s * math.Sin(2*math.Pi*6000*t16)
	}
	amp500 := math.Hypot(re500, im500)
	amp6k := math.Hypot(re6k, im6k)
	attenDB := 20 * math.Log10((amp500/3000.0)/max(amp6k/10000.0, 1e-6))
	t.Logf("10kHz->6kHz alias rejection vs 500Hz passband: %.2f dB", attenDB)
	if attenDB < 30.0 {
		t.Fatalf("insufficient anti-aliasing rejection: %.2f dB", attenDB)
	}

	// Byte-exact invariance under 1-byte source & 7-byte read splits.
	rSplit, err := NewAECReader(io.NopCloser(iotest.OneByteReader(bytes.NewReader(raw))), 48000, 6, []int{0, 1, 2, 3}, []int{4, 5})
	if err != nil {
		t.Fatal(err)
	}
	var gotSplit []byte
	small := make([]byte, 7)
	for {
		n, rErr := rSplit.Read(small)
		if n > 0 {
			gotSplit = append(gotSplit, small[:n]...)
		}
		if rErr == io.EOF {
			break
		}
		if rErr != nil {
			t.Fatal(rErr)
		}
	}
	if !bytes.Equal(gotFull, gotSplit) {
		t.Fatalf("AECReader chunk split mismatch: full=%d split=%d", len(gotFull), len(gotSplit))
	}

	// Trailing incomplete 12-byte frame must return io.ErrUnexpectedEOF.
	trunc, err := NewAECReader(io.NopCloser(bytes.NewReader(append(append([]byte(nil), raw...), 1, 2, 3))), 48000, 6, []int{0, 1, 2, 3}, []int{4, 5})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(trunc); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("expected ErrUnexpectedEOF on truncated 6ch tail, got %v", err)
	}
}

func TestAECProcessor_BroadbandPlaybackAndFarEndStepChange(t *testing.T) {
	proc := NewAECProcessor()
	const total = 16000 * 4 // 4 seconds @ 16 kHz

	// Modulated broadband colored signal simulating music/speech playback + step-up at 2.0s.
	ref := make([]float32, total)
	state := uint32(0x12345678)
	var lp float32
	for n := 0; n < total; n++ {
		state = state*1664525 + 1013904223
		white := (float32(state>>16)/32768.0 - 1.0)
		lp = 0.65*lp + 0.35*white
		gain := float32(4000)
		if n >= 16000*2 {
			gain = 11000 // +9 dB speaker step-up!
		}
		ref[n] = lp * gain
	}

	mic := make([]float32, total)
	// Acoustic IR at 35 ms (560 samples) + room decay
	for n := 720; n < total; n++ {
		mic[n] = 0.42*ref[n-560] - 0.19*ref[n-579] + 0.11*ref[n-621] - 0.05*ref[n-710]
	}

	out := make([]float32, total)
	var micB, refB, outB [aecBlockSamples]float32
	for off := 0; off+aecBlockSamples <= total; off += aecBlockSamples {
		copy(micB[:], mic[off:])
		copy(refB[:], ref[off:])
		proc.ProcessBlock(micB[:], refB[:], outB[:])
		copy(out[off:], outB[:])
	}

	measureERLE := func(from, to int) float64 {
		var inSq, outSq float64
		for i := from; i < to; i++ {
			inSq += float64(mic[i]) * float64(mic[i])
			outSq += float64(out[i]) * float64(out[i])
		}
		return 10 * math.Log10(inSq/max(outSq, 1.0))
	}
	erle1 := measureERLE(int(1.0*16000), int(1.9*16000))
	erle2 := measureERLE(int(2.8*16000), int(3.9*16000))
	t.Logf("Broadband AEC ERLE before step=%.2f dB, after +9dB step=%.2f dB", erle1, erle2)
	if erle1 < 15.0 || erle2 < 15.0 {
		t.Fatalf("expected broadband ERLE >= 15 dB before/after step-up (got %.2f / %.2f)", erle1, erle2)
	}
}

func TestAECReader_96kHz13ChOrionLayout(t *testing.T) {
	const n96 = 96000 / 2 // 0.5s @ 96 kHz -> ~8000 samples @ 16 kHz
	raw := make([]byte, n96*13*2)
	for i := 0; i < n96; i++ {
		tf := float64(i) / 96000.0
		ref := int16(5000 * math.Sin(2*math.Pi*440.0*tf))
		// Echo on mics [0..5], speaker ref on [6..10], junk/ultrasound on [11..12].
		echo := int16(2000 * math.Sin(2*math.Pi*440.0*tf))
		off := i * 26
		for m := 0; m < 6; m++ {
			binary.LittleEndian.PutUint16(raw[off+m*2:], uint16(echo))
		}
		for r := 6; r <= 10; r++ {
			binary.LittleEndian.PutUint16(raw[off+r*2:], uint16(ref))
		}
		usNeg := int16(-15000)
		binary.LittleEndian.PutUint16(raw[off+11*2:], uint16(15000))
		binary.LittleEndian.PutUint16(raw[off+12*2:], uint16(usNeg))
	}
	r, err := NewAECReader(io.NopCloser(bytes.NewReader(raw)), 96000, 13, []int{0, 1, 2, 3, 4, 5}, []int{6, 7, 8, 9, 10})
	if err != nil {
		t.Fatalf("NewAECReader 96kHz 13ch: %v", err)
	}
	got, err := io.ReadAll(r)
	_ = r.Close()
	if err != nil {
		t.Fatalf("ReadAll 96kHz AEC: %v", err)
	}
	if len(got) < 10000 {
		t.Fatalf("expected ~0.5s 16kHz PCM (>=10000 bytes), got %d", len(got))
	}
}

func BenchmarkAECProcessor_ProcessBlock(b *testing.B) {
	proc := NewAECProcessor()
	var mic, ref, out [aecBlockSamples]float32
	for i := 0; i < aecBlockSamples; i++ {
		ref[i] = float32(4000 * math.Sin(0.2*float64(i)))
		mic[i] = float32(2000 * math.Sin(0.2*float64(i)+0.4))
	}
	b.SetBytes(aecBlockSamples * 2)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		proc.ProcessBlock(mic[:], ref[:], out[:])
	}
}

func TestAECReader_96kHzAntiAliasingRejection(t *testing.T) {
	// Verify that 96 kHz -> 16 kHz FIR rejects both low-band (10 kHz) and
	// ultrasonic/near-48kHz aliases (40 kHz, 44 kHz -> 4 kHz) cleanly.
	const total96 = 19200 // 200 ms @ 96 kHz
	makeStream := func(freqHz float64) []byte {
		raw := make([]byte, total96*8*2) // 8ch S16_LE (Midi-like 96kHz width)
		for i := 0; i < total96; i++ {
			v := int16(12000 * math.Sin(2*math.Pi*freqHz*float64(i)/96000.0))
			off := i * 8 * 2
			binary.LittleEndian.PutUint16(raw[off:], uint16(v))
		}
		return raw
	}
	measureRMS := func(freqHz float64) float64 {
		r, err := NewAECReader(io.NopCloser(bytes.NewReader(makeStream(freqHz))), 96000, 8, []int{0}, []int{4})
		if err != nil {
			t.Fatal(err)
		}
		out, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		// Skip first 320 samples (20 ms) of filter/DC startup transient.
		var sumSq float64
		start := 320
		cnt := len(out)/2 - start
		for i := start; i < len(out)/2; i++ {
			s := float64(int16(binary.LittleEndian.Uint16(out[i*2:])))
			sumSq += s * s
		}
		return math.Sqrt(sumSq / float64(cnt))
	}

	passRMS := measureRMS(1000)
	for _, aliasHz := range []float64{10000, 40000, 44000} {
		aliasRMS := measureRMS(aliasHz)
		rejDB := 20 * math.Log10(passRMS/math.Max(aliasRMS, 1e-6))
		t.Logf("96->16 kHz %.0f Hz alias rejection vs 1 kHz passband: %.2f dB", aliasHz, rejDB)
		if rejDB < 50.0 {
			t.Fatalf("insufficient 96->16 kHz alias rejection at %.0f Hz: %.2f dB (< 50 dB)", aliasHz, rejDB)
		}
	}
}
