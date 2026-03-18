package scanner

import "testing"

func TestIsAudioFile(t *testing.T) {
	tests := []struct {
		path     string
		expected bool
	}{
		{"test.mp3", true},
		{"test.flac", true},
		{"test.ogg", true},
		{"test.m4a", true},
		{"test.txt", false},
		{"test.jpg", false},
		{"/path/to/song.MP3", true},
	}

	for _, test := range tests {
		if result := isAudioFile(test.path); result != test.expected {
			t.Errorf("isAudioFile(%s) = %v; want %v", test.path, result, test.expected)
		}
	}
}

func TestNormalizeLanguage(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		// Empty / whitespace-only
		{"", ""},
		{"   ", ""},

		// Single value
		{"English", "English"},
		{"  English  ", "English"},

		// Multi-valued with semicolons
		{"English;German", "English; German"},
		{"English; German", "English; German"},
		{" English ; German ; French ", "English; German; French"},

		// Deduplication (case-insensitive)
		{"English;english", "English"},
		{"English;ENGLISH;english", "English"},
		{"English;German;english;German", "English; German"},

		// Empty entries after split
		{"English;;German", "English; German"},
		{";English;", "English"},
		{";;;", ""},

		// Whitespace-only entries after split
		{"English; ; German", "English; German"},
	}

	for _, test := range tests {
		result := normalizeLanguage(test.input)
		if result != test.expected {
			t.Errorf("normalizeLanguage(%q) = %q; want %q", test.input, result, test.expected)
		}
	}
}
