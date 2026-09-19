package models

import (
	"context"
	"strings"
	"unicode"
)

// SplitArtistString intelligently parses an artist string into individual artists
// Uses delimiters with spaces to avoid false positives (e.g., "&TEAM" stays intact)
func SplitArtistString(artistString string) []string {
	if artistString == "" {
		return []string{}
	}

	// Try delimiters in priority order
	delimiters := []string{
		" & ",         // Most common: "Artist1 & Artist2"
		" and ",       // Alternative: "Artist1 and Artist2"
		", ",          // Lists: "Artist1, Artist2, Artist3"
		" x ",         // Modern collaboration: "Artist1 x Artist2"
		" feat. ",     // Featured: "Artist1 feat. Artist2"
		" ft. ",       // Featured (short): "Artist1 ft. Artist2"
		" featuring ", // Featured (long)
		" with ",      // Collaboration: "Artist1 with Artist2"
	}

	for _, delimiter := range delimiters {
		if strings.Contains(artistString, delimiter) {
			parts := strings.Split(artistString, delimiter)
			var artists []string
			for _, part := range parts {
				trimmed := strings.TrimSpace(part)
				if trimmed != "" {
					artists = append(artists, trimmed)
				}
			}
			if len(artists) > 1 {
				return artists
			}
		}
	}

	// No delimiter found, return as single artist
	return []string{strings.TrimSpace(artistString)}
}

// SplitProducerEngineerString splits producer/engineer names on semicolons
// Used for fields that use ; as the only delimiter (e.g., "Producer1; Producer2")
func SplitProducerEngineerString(namesString string) []string {
	if namesString == "" {
		return []string{}
	}

	parts := strings.Split(namesString, ";")
	var names []string
	for _, part := range parts {
		trimmed := strings.TrimSpace(part)
		if trimmed != "" {
			names = append(names, trimmed)
		}
	}
	return names
}

// DeriveArtistSortName generates a sort-friendly name for an artist
// Handles "The X", "A X", and "An X" patterns.
// All other names are kept as-is (no "LastName, FirstName" transformation)
func DeriveArtistSortName(name string) string {
	trimmed := strings.TrimSpace(name)

	// Handle "The X" pattern
	if strings.HasPrefix(trimmed, "The ") && len(trimmed) > 4 {
		rest := trimmed[4:]
		return rest + ", The"
	}

	// Handle "A X" pattern (but not for special cases like "A$AP")
	if strings.HasPrefix(trimmed, "A ") && len(trimmed) > 3 {
		// Check if the word after "A " starts with a special character
		parts := strings.Fields(trimmed)
		if len(parts) >= 2 {
			secondWord := parts[1]
			// Only apply "A" prefix transformation if second word starts with letter
			if len(secondWord) > 0 && unicode.IsLetter(rune(secondWord[0])) {
				rest := trimmed[2:]
				return rest + ", A"
			}
		}
	}

	// Handle "An X" pattern
	if strings.HasPrefix(trimmed, "An ") && len(trimmed) > 4 {
		rest := trimmed[3:]
		return rest + ", An"
	}

	// Default: use name as-is
	return trimmed
}

// GetOrCreateArtistsFromString parses an artist string and creates/retrieves artist IDs
// Returns array of artist IDs in the order they appear
func GetOrCreateArtistsFromString(artistString string) ([]int, error) {
	return GetOrCreateArtistsFromStringWithSortContext(context.Background(), artistString, "")
}

// GetOrCreateArtistsFromStringWithSort parses an artist string and creates/retrieves artist IDs
// with optional sort name for single-artist cases. For multiple artists, derives sort names.
// Returns array of artist IDs in the order they appear.
func GetOrCreateArtistsFromStringWithSort(artistString string, sortName string) ([]int, error) {
	return GetOrCreateArtistsFromStringWithSortContext(context.Background(), artistString, sortName)
}

func GetOrCreateArtistsFromStringWithSortContext(ctx context.Context, artistString string, sortName string) ([]int, error) {
	artistNames := SplitArtistString(artistString)
	var artistIDs []int

	// If we have a single artist and a sort name is provided, use it
	if len(artistNames) == 1 && sortName != "" {
		id, err := GetOrCreateArtistContext(ctx, artistNames[0], sortName)
		if err != nil {
			return nil, err
		}
		artistIDs = append(artistIDs, id)
	} else {
		// Multiple artists or no sort name provided - derive sort names for each
		for _, name := range artistNames {
			derivedSortName := DeriveArtistSortName(name)
			id, err := GetOrCreateArtistContext(ctx, name, derivedSortName)
			if err != nil {
				return nil, err
			}
			artistIDs = append(artistIDs, id)
		}
	}

	return artistIDs, nil
}
