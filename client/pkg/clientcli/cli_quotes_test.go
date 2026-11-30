package clientcli

import (
	"testing"
)

func TestStripOuterQuotes(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "empty string",
			input:    "",
			expected: "",
		},
		{
			name:     "plain string without quotes",
			input:    "hello world",
			expected: "hello world",
		},
		{
			name:     "double quoted string",
			input:    `"какая погода"`,
			expected: "какая погода",
		},
		{
			name:     "single quoted string",
			input:    `'включи музыку'`,
			expected: "включи музыку",
		},
		{
			name:     "nested quotes",
			input:    `"'алиса'"`,
			expected: "алиса",
		},
		{
			name:     "string with whitespace and quotes",
			input:    `   "  громкость 15  "   `,
			expected: "громкость 15",
		},
		{
			name:     "unmatched quotes",
			input:    `"hello'`,
			expected: `"hello'`,
		},
		{
			name:     "quote inside string",
			input:    `he said "hello"`,
			expected: `he said "hello"`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := stripOuterQuotes(tt.input)
			if got != tt.expected {
				t.Errorf("stripOuterQuotes(%q) = %q, want %q", tt.input, got, tt.expected)
			}
		})
	}
}
