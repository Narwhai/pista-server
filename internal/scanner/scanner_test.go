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
