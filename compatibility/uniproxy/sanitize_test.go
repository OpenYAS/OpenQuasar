package uniproxy

import (
	"testing"
)

func TestSanitizeUTF8(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "valid utf8 string",
			input:    "Привет, как дела?",
			expected: "Привет, как дела?",
		},
		{
			name:     "ascii string",
			input:    "hello world 123",
			expected: "hello world 123",
		},
		{
			name:     "empty string",
			input:    "",
			expected: "",
		},
		{
			name: "cp866 encoded text",
			// "Привет" in CP866:
			// П = 0x8F, р = 0xE0, и = 0xA8, в = 0xA2, е = 0xA5, т = 0xE2
			input:    string([]byte{0x8F, 0xE0, 0xA8, 0xA2, 0xA5, 0xE2}),
			expected: "Привет",
		},
		{
			name: "windows-1251 encoded text",
			// "Привет" in Windows-1251:
			// П = 0xCF, р = 0xF0, и = 0xE8, в = 0xE2, е = 0xE5, т = 0xF2
			input:    string([]byte{0xCF, 0xF0, 0xE8, 0xE2, 0xE5, 0xF2}),
			expected: "Привет",
		},
		{
			name: "cp866 with yo",
			// "Ёж" in CP866: Ё = 0xF0, ж = 0xA6
			input:    string([]byte{0xF0, 0xA6}),
			expected: "Ёж",
		},
		{
			name: "windows-1251 with yo",
			// "Ёлка" in CP1251: Ё = 0xA8, л = 0xEB, к = 0xEA, а = 0xE0
			input:    string([]byte{0xA8, 0xEB, 0xEA, 0xE0}),
			expected: "Ёлка",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := SanitizeUTF8(tt.input)
			if got != tt.expected {
				t.Errorf("SanitizeUTF8() = %q, want %q", got, tt.expected)
			}
		})
	}
}
