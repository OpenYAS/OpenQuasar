package scoring

import "strings"

// SensitivityPreset returns normalized spotter sensitivity name, neural score threshold, and minimum PCM peak amplitude.
func SensitivityPreset(level string) (sensitivity string, threshold float64, minAmplitude int) {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "high", "sensitive":
		return "high", 0.38, 250
	case "low", "strict":
		return "low", 0.52, 450
	default:
		return "medium", 0.44, 300
	}
}
