package alice

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestPhraseChunkerAcrossDeltas(t *testing.T) {
	var got []string
	chunker := phraseChunker{emit: func(phrase string) error {
		got = append(got, phrase)
		return nil
	}}
	fence := strings.Repeat(string(rune(0x60)), 3)
	parts := []string{"Где находится г. Моск", "ва? Число 3.", "14. Dr. Smith!", " **Ссылка https://example.org/a.b рядом.** ", fence[:2], fence[2:] + "go\nsecret()\n", fence + "\nПоследняя"}
	for _, part := range parts {
		if err := chunker.feed(part); err != nil {
			t.Fatal(err)
		}
	}
	if err := chunker.flush(); err != nil {
		t.Fatal(err)
	}
	want := []string{"Где находится г. Москва?", "Число 3.14.", "Dr. Smith!", "Ссылка https://example.org/a.b рядом.", "Последняя"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestPhraseChunkerLimit(t *testing.T) {
	var fragments int
	chunker := phraseChunker{emit: func(phrase string) error {
		if len([]rune(phrase)) > maxPhraseRunes {
			t.Error("oversized phrase")
		}
		fragments++
		return nil
	}}
	if err := chunker.feed(strings.Repeat("Что? ", maxVoicePhrases+1)); !errors.Is(err, errVoiceOutputLimit) || fragments != maxVoicePhrases {
		t.Fatalf("phrase budget allowed %d fragments and returned %v", fragments, err)
	}
}
