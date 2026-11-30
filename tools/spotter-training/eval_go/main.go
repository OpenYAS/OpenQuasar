// Command eval_go extracts OpenQuasar's exact DSP coefficients for training parity
// and evaluates OQMW v1 MixConvNet wake-word models through spotter.Engine.
package main

import (
	"encoding/binary"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"openquasar/client/pkg/spotter"
	"openquasar/client/pkg/spotter/dsp"
)

func readWAVInt16(path string) ([]int16, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(raw) < 44 || string(raw[:4]) != "RIFF" {
		return nil, fmt.Errorf("not RIFF WAV: %s", path)
	}
	off := 12
	var channels uint16 = 1
	var sampleRate uint32 = 16000
	var bitsPerSample uint16 = 16
	var data []byte
	for off+8 <= len(raw) {
		id := string(raw[off : off+4])
		sz := int(binary.LittleEndian.Uint32(raw[off+4 : off+8]))
		off += 8
		if off+sz > len(raw) {
			sz = len(raw) - off
		}
		if id == "fmt " && sz >= 16 {
			channels = binary.LittleEndian.Uint16(raw[off+2 : off+4])
			sampleRate = binary.LittleEndian.Uint32(raw[off+4 : off+8])
			bitsPerSample = binary.LittleEndian.Uint16(raw[off+14 : off+16])
		} else if id == "data" {
			data = raw[off : off+sz]
			break
		}
		off += sz + (sz & 1)
	}
	if sampleRate != 16000 || channels != 1 || bitsPerSample != 16 {
		return nil, fmt.Errorf("unsupported WAV %dHz %dch %dbit in %s", sampleRate, channels, bitsPerSample, path)
	}
	n := len(data) / 2
	out := make([]int16, n)
	for i := 0; i < n; i++ {
		out[i] = int16(binary.LittleEndian.Uint16(data[i*2:]))
	}
	return out, nil
}

func dumpDSPWeights(outPath string) error {
	mel := dsp.NewMelFilterbank(16000, 512, 40, 20.0, 8000.0)
	power := make([]float32, 257)
	out := make([]float32, 40)
	weights := make([]float32, 40*257)
	mel.ExtractLogMel(power, out)
	epsThresh := math.Exp(float64(out[0])) * 1.1
	for k := 0; k < 257; k++ {
		power[k] = 1.0
		mel.ExtractLogMel(power, out)
		for m := 0; m < 40; m++ {
			v := math.Exp(float64(out[m]))
			if v > epsThresh {
				weights[m*257+k] = float32(v)
			}
		}
		power[k] = 0
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return err
	}
	f, err := os.Create(outPath)
	if err != nil {
		return err
	}
	defer f.Close()
	ham := make([]float32, 400)
	for n := range ham {
		ham[n] = float32(0.54 - 0.46*math.Cos(2*math.Pi*float64(n)/399))
	}
	if err := binary.Write(f, binary.LittleEndian, ham); err != nil {
		return err
	}
	return binary.Write(f, binary.LittleEndian, weights)
}

func scaleAndMix(sig []int16, gain float64, bg []int16, snrDB float64) []int16 {
	n := len(sig)
	out := make([]int16, n)
	var sigE, bgE float64
	for i := 0; i < n; i++ {
		s := float64(sig[i]) * gain
		sigE += s * s
		if len(bg) > 0 {
			b := float64(bg[i%len(bg)])
			bgE += b * b
		}
	}
	var bgScale float64
	if len(bg) > 0 && bgE > 0 && sigE > 0 {
		sigRMS := math.Sqrt(sigE / float64(n))
		bgRMS := math.Sqrt(bgE / float64(n))
		bgScale = sigRMS * math.Pow(10.0, -snrDB/20.0) / bgRMS
	}
	for i := 0; i < n; i++ {
		v := float64(sig[i]) * gain
		if bgScale > 0 {
			v += float64(bg[i%len(bg)]) * bgScale
		}
		if v > 32767 {
			v = 32767
		} else if v < -32768 {
			v = -32768
		}
		out[i] = int16(v)
	}
	return out
}

func loadClips(dir string, limit int) [][]int16 {
	files, _ := filepath.Glob(filepath.Join(dir, "*.wav"))
	sort.Strings(files)
	var out [][]int16
	for _, p := range files {
		if limit > 0 && len(out) >= limit {
			break
		}
		if w, err := readWAVInt16(p); err == nil && len(w) > 8000 {
			out = append(out, w)
		}
	}
	return out
}

func evalBenchmark(dataRoot, modelPath, keyword, backend string) error {
	discardLg := log.New(io.Discard, "", 0)
	noises := loadClips(filepath.Join(dataRoot, "val_noise"), 60)
	music := loadClips(filepath.Join(dataRoot, "val_music"), 60)

	type spec struct {
		name    string
		dir     string
		tailPad int
		gain    float64
		bgType  string // "", "noise", "music"
		snrDB   float64
	}
	specs := []spec{
		{"val_pos_real_raw", "val_pos_real", 0, 1.0, "", 0},
		{"val_pos_real_pad250ms", "val_pos_real", 4000, 1.0, "", 0},
		{"val_pos_real_quiet_0.25x", "val_pos_real", 4000, 0.25, "", 0},
		{"val_pos_real_snr10dB", "val_pos_real", 4000, 1.0, "noise", 10},
		{"val_pos_real_snr5dB", "val_pos_real", 4000, 1.0, "noise", 5},
		{"val_pos_real_music5dB", "val_pos_real", 4000, 1.0, "music", 5},
		{"val_pos_real_music0dB", "val_pos_real", 4000, 1.0, "music", 0},
		{"val_pos_golos_test", "val_pos_golos_test", 1600, 1.0, "", 0},
		{"val_pos_farfield", "val_pos_farfield", 1600, 1.0, "", 0},
		{"val_pos_silero", "val_pos_silero", 1600, 1.0, "", 0},
		{"val_pos_edge", "val_pos_edge", 1600, 1.0, "", 0},
		{"val_neg_hard", "val_neg_hard", 0, 1.0, "", 0},
		{"val_neg_edge", "val_neg_edge", 0, 1.0, "", 0},
		{"val_noise", "val_noise", 0, 1.0, "", 0},
		{"val_music", "val_music", 0, 1.0, "", 0},
		{"val_neg_golos_val", "val_neg_golos_val", 0, 1.0, "", 0},
		{"val_neg_golos_test", "val_neg_golos_test", 0, 1.0, "", 0},
		{"val_neg_farfield", "val_neg_farfield", 0, 1.0, "", 0},
	}

	thresholds := []float32{0.38, 0.44, 0.52, 0.60, 0.70}
	chunk := make([]byte, 320)
	type splitRes struct {
		Files     int                `json:"files"`
		TotalSec  float64            `json:"total_sec"`
		ElapsedMs float64            `json:"elapsed_ms"`
		Hits      map[string]int     `json:"hits"`
		FAHr      map[string]float64 `json:"fa_per_hr,omitempty"`
	}
	results := make(map[string]splitRes)

	for _, sp := range specs {
		var bgs [][]int16
		switch sp.bgType {
		case "noise":
			bgs = noises
		case "music":
			bgs = music
		}
		if sp.bgType != "" && len(bgs) == 0 {
			continue
		}
		files, _ := filepath.Glob(filepath.Join(dataRoot, sp.dir, "*.wav"))
		if len(files) == 0 {
			continue
		}
		sort.Strings(files)
		hits := make(map[string]int)
		faHr := make(map[string]float64)
		var totSec float64
		t0 := time.Now()

		for fi, fn := range files {
			samples, err := readWAVInt16(fn)
			if err != nil {
				continue
			}
			totSec += float64(len(samples)) / 16000.0
			if sp.tailPad > 0 {
				samples = append(samples, make([]int16, sp.tailPad)...)
			}
			if sp.gain != 1.0 || len(bgs) > 0 {
				var bg []int16
				if len(bgs) > 0 {
					bg = bgs[fi%len(bgs)]
				}
				samples = scaleAndMix(samples, sp.gain, bg, sp.snrDB)
			}
			cfg := spotter.DefaultConfig()
			cfg.Keyword = keyword
			if backend != "" {
				cfg.Backend = backend
			}
			if modelPath != "" {
				cfg.ModelPath = modelPath
			}
			cfg.Threshold = 0.999
			cfg.MinAmplitude = 120
			eng := spotter.NewEngine(cfg, nil, discardLg)
			var maxScore float32
			for off := 0; off+160 <= len(samples); off += 160 {
				for i := 0; i < 160; i++ {
					binary.LittleEndian.PutUint16(chunk[i*2:], uint16(samples[off+i]))
				}
				_, sc := eng.ProcessChunk(chunk)
				if sc > maxScore {
					maxScore = sc
				}
			}
			for _, th := range thresholds {
				if maxScore >= th {
					hits[fmt.Sprintf("%.2f", th)]++
				}
			}
		}
		elMs := float64(time.Since(t0).Microseconds()) / 1000.0
		if strings.Contains(sp.name, "neg") || sp.name == "val_noise" || sp.name == "val_music" {
			hrs := totSec / 3600.0
			for k, v := range hits {
				if hrs > 0 {
					faHr[k] = math.Round(float64(v)/hrs*100) / 100
				}
			}
		}
		results[sp.name] = splitRes{
			Files:     len(files),
			TotalSec:  math.Round(totSec*10) / 10,
			ElapsedMs: math.Round(elMs*10) / 10,
			Hits:      hits,
			FAHr:      faHr,
		}
	}

	out := map[string]any{
		"keyword":    keyword,
		"model_path": modelPath,
		"splits":     results,
	}
	enc, _ := json.MarshalIndent(out, "", "  ")
	fmt.Println(string(enc))
	return nil
}

func main() {
	mode := flag.String("mode", "bench", "weights|bench")
	outPath := flag.String("out", "dsp_weights.bin", "output file for -mode weights")
	dataRoot := flag.String("data", "", "prepared dataset directory for -mode bench")
	modelPath := flag.String("model", "", "optional custom OQMW file path (defaults to embedded model)")
	keyword := flag.String("kw", "alisa", "keyword (alisa|yandex|custom)")
	backend := flag.String("backend", "builtin", "spotter backend (builtin|phonetic)")
	flag.Parse()

	switch *mode {
	case "weights":
		if err := dumpDSPWeights(*outPath); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	case "bench":
		if *dataRoot == "" {
			fmt.Fprintln(os.Stderr, "-data is required for -mode bench")
			os.Exit(2)
		}
		if err := evalBenchmark(*dataRoot, *modelPath, *keyword, *backend); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	default:
		fmt.Fprintf(os.Stderr, "unknown mode: %q\n", *mode)
		os.Exit(2)
	}
}
