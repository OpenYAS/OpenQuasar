package spotify

import (
	"testing"
)

func TestParsePlaybackCommand(t *testing.T) {
	tests := []struct {
		input    string
		expected CommandAction
	}{
		{"дальше", ActionNext},
		{"следующий трек", ActionNext},
		{"включи следующую песню", ActionNext},
		{"алиса переключи вперед пожалуйста", ActionNext},
		{"предыдущий трек", ActionPrevious},
		{"назад", ActionPrevious},
		{"пауза", ActionPause},
		{"поставь на паузу", ActionPause},
		{"поставьте музыку на паузу", ActionPause},
		{"приостанови трек", ActionPause},
		{"продолжи", ActionResume},
		{"возобнови воспроизведение", ActionResume},
		{"сними с паузы", ActionResume},
		{"играй", ActionResume},
		{"стоп", ActionStop},
		{"хватит", ActionStop},
		{"останови музыку", ActionStop},
		{"выключи трек", ActionStop},
		{"сначала", ActionRestart},
		{"повтори песню", ActionRestart},
		{"включи трек сначала", ActionRestart},
		{"какая погода", ActionNone},
		{"сколько времени", ActionNone},
	}

	for _, tt := range tests {
		got := ParsePlaybackCommand(tt.input)
		if got != tt.expected {
			t.Errorf("ParsePlaybackCommand(%q) = %q, want %q", tt.input, got, tt.expected)
		}
	}
}

func TestIsGenreQuery(t *testing.T) {
	genre := []string{"рок", "музыка 80-х", "включи джаз", "рэп", "классическую музыку", "музыка 2000-х"}
	notGenre := []string{"queen bohemian rhapsody", "кино пачка сигарет", "yesterday", "земфира"}

	for _, q := range genre {
		if !isGenreQuery(q) {
			t.Errorf("isGenreQuery(%q) = false, want true", q)
		}
	}
	for _, q := range notGenre {
		if isGenreQuery(q) {
			t.Errorf("isGenreQuery(%q) = true, want false", q)
		}
	}
}

func TestParseVoiceMusicQuery(t *testing.T) {
	tests := []struct {
		input            string
		expectedQuery    string
		expectedExplicit bool
	}{
		{
			input:            "включи Queen в спотифай",
			expectedQuery:    "queen",
			expectedExplicit: true,
		},
		{
			input:            "поставь песню Bohemian Rhapsody на spotify",
			expectedQuery:    "bohemian rhapsody",
			expectedExplicit: true,
		},
		{
			input:            "включи группу кино через спотифай пожалуйста",
			expectedQuery:    "кино",
			expectedExplicit: true,
		},
		{
			input:            "включи рок",
			expectedQuery:    "рок",
			expectedExplicit: false,
		},
		{
			input:            "поставь трек Yesterday",
			expectedQuery:    "yesterday",
			expectedExplicit: false,
		},
		{
			input:            "алиса включи исполнителя Земфира со spotify",
			expectedQuery:    "земфира",
			expectedExplicit: true,
		},
	}

	for _, tt := range tests {
		q, explicit := ParseVoiceMusicQuery(tt.input)
		if q != tt.expectedQuery || explicit != tt.expectedExplicit {
			t.Errorf("ParseVoiceMusicQuery(%q) = (%q, %v), want (%q, %v)",
				tt.input, q, explicit, tt.expectedQuery, tt.expectedExplicit)
		}
	}
}
