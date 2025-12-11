package models

import (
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

// DeriveArtistSortName generates a sort-friendly name for an artist
// Examples:
//
//	"The Beatles" -> "Beatles, The"
//	"A Tribe Called Quest" -> "Tribe Called Quest, A"
//	"John Smith" -> "Smith, John" (if has first/last name pattern)
//	"deadmau5" -> "deadmau5" (keep as-is for stage names)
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

	// Check if it looks like "FirstName LastName" (2 words, both capitalized)
	// But avoid stage names with special characters like "A$AP Rocky"
	parts := strings.Fields(trimmed)
	if len(parts) == 2 {
		first, last := parts[0], parts[1]
		// Check if both words are "normal" (only letters, no special chars)
		firstIsNormal := len(first) > 0 && isAllLetters(first)
		lastIsNormal := len(last) > 0 && isAllLetters(last)

		// Both start with uppercase letter and are normal words = likely real name
		if firstIsNormal && lastIsNormal &&
			unicode.IsUpper(rune(first[0])) && unicode.IsUpper(rune(last[0])) {
			return last + ", " + first
		}
	}

	// Default: use name as-is for stage names, single words, etc.
	return trimmed
}

// isAllLetters checks if a string contains only letters (no special characters)
func isAllLetters(s string) bool {
	for _, r := range s {
		if !unicode.IsLetter(r) {
			return false
		}
	}
	return true
}

// GetOrCreateArtistsFromString parses an artist string and creates/retrieves artist IDs
// Returns array of artist IDs in the order they appear
func GetOrCreateArtistsFromString(artistString string) ([]int, error) {
	artistNames := SplitArtistString(artistString)
	var artistIDs []int

	for _, name := range artistNames {
		sortName := DeriveArtistSortName(name)
		id, err := GetOrCreateArtist(name, sortName)
		if err != nil {
			return nil, err
		}
		artistIDs = append(artistIDs, id)
	}

	return artistIDs, nil
}
