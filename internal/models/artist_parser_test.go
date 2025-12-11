package models

import (
	"reflect"
	"testing"
)

func TestSplitArtistString(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected []string
	}{
		{
			name:     "Ampersand with spaces",
			input:    "Armand Hammer & The Alchemist",
			expected: []string{"Armand Hammer", "The Alchemist"},
		},
		{
			name:     "Ampersand in artist name",
			input:    "&TEAM",
			expected: []string{"&TEAM"},
		},
		{
			name:     "Comma-separated list",
			input:    "Artist1, Artist2, Artist3",
			expected: []string{"Artist1", "Artist2", "Artist3"},
		},
		{
			name:     "Single artist",
			input:    "Crumb",
			expected: []string{"Crumb"},
		},
		{
			name:     "Featured artist with feat.",
			input:    "Faye Webster feat. Father",
			expected: []string{"Faye Webster", "Father"},
		},
		{
			name:     "Featured artist with ft.",
			input:    "Artist ft. Featured",
			expected: []string{"Artist", "Featured"},
		},
		{
			name:     "And with spaces",
			input:    "Simon and Garfunkel",
			expected: []string{"Simon", "Garfunkel"},
		},
		{
			name:     "Modern x notation",
			input:    "Artist1 x Artist2",
			expected: []string{"Artist1", "Artist2"},
		},
		{
			name:     "Empty string",
			input:    "",
			expected: []string{},
		},
		{
			name:     "Multiple ampersands",
			input:    "Artist1 & Artist2 & Artist3",
			expected: []string{"Artist1", "Artist2", "Artist3"},
		},
		{
			name:     "With spacing",
			input:    "Artist with Collaborator",
			expected: []string{"Artist", "Collaborator"},
		},
		{
			name:     "Featuring (long form)",
			input:    "Main Artist featuring Guest",
			expected: []string{"Main Artist", "Guest"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := SplitArtistString(tt.input)
			if !reflect.DeepEqual(result, tt.expected) {
				t.Errorf("SplitArtistString(%q) = %v, want %v", tt.input, result, tt.expected)
			}
		})
	}
}

func TestDeriveArtistSortName(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "The prefix",
			input:    "The Beatles",
			expected: "Beatles, The",
		},
		{
			name:     "A prefix (normal word)",
			input:    "A Tribe Called Quest",
			expected: "Tribe Called Quest, A",
		},
		{
			name:     "An prefix",
			input:    "An Artist",
			expected: "Artist, An",
		},
		{
			name:     "First Last name",
			input:    "John Smith",
			expected: "Smith, John",
		},
		{
			name:     "Stage name lowercase",
			input:    "deadmau5",
			expected: "deadmau5",
		},
		{
			name:     "Special character in name (A$AP)",
			input:    "A$AP Rocky",
			expected: "A$AP Rocky",
		},
		{
			name:     "&TEAM",
			input:    "&TEAM",
			expected: "&TEAM",
		},
		{
			name:     "Single word",
			input:    "Crumb",
			expected: "Crumb",
		},
		{
			name:     "The Alchemist",
			input:    "The Alchemist",
			expected: "Alchemist, The",
		},
		{
			name:     "Armand Hammer (two capitalized words)",
			input:    "Armand Hammer",
			expected: "Hammer, Armand",
		},
		{
			name:     "Three words",
			input:    "Big Thief Band",
			expected: "Big Thief Band",
		},
		{
			name:     "BODY MEAT (all caps)",
			input:    "BODY MEAT",
			expected: "MEAT, BODY",
		},
		{
			name:     "Faye Webster",
			input:    "Faye Webster",
			expected: "Webster, Faye",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := DeriveArtistSortName(tt.input)
			if result != tt.expected {
				t.Errorf("DeriveArtistSortName(%q) = %q, want %q", tt.input, result, tt.expected)
			}
		})
	}
}
