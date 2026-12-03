// Package pairing implements RFC 8628-inspired phrase enrollment (A-02): a vetted
// 2048-word list, uniform crypto/rand phrase sampling, enrollment state machine,
// rate limiting and admin approval. Only sha256 hashes of device codes and
// normalized phrases are stored; phrases and device codes are never logged.
package pairing

import (
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"fmt"
	"math/big"
	"strings"
	"unicode"
)

//go:embed wordlist.txt
var wordlistRaw string

// WordListSize is the number of words in the phrase word list (2^11, 11 bits/word).
const WordListSize = 2048

// PhraseWords is the number of words in a user phrase (4 words ≈ 44 bits).
const PhraseWords = 4

var words = loadWords()

// loadWords parses and validates the embedded word list at init. A malformed list
// is a build-time bug and panics. The vetting contract behind the file (suitability,
// distinct first four letters, no homophone pairs) is asserted by TestWordListVetting
// in wordlist_test.go.
func loadWords() []string {
	lines := strings.Split(strings.TrimSpace(wordlistRaw), "\n")
	if len(lines) != WordListSize {
		panic(fmt.Sprintf("pairing: word list must have exactly %d words, got %d", WordListSize, len(lines)))
	}
	seen := make(map[string]bool, WordListSize)
	for i, w := range lines {
		if len(w) < 3 || len(w) > 7 {
			panic(fmt.Sprintf("pairing: word %d %q must be 3-7 letters", i, w))
		}
		for j := 0; j < len(w); j++ {
			if w[j] < 'a' || w[j] > 'z' {
				panic(fmt.Sprintf("pairing: word %d %q must be lowercase a-z", i, w))
			}
		}
		if seen[w] {
			panic(fmt.Sprintf("pairing: duplicate word %q", w))
		}
		seen[w] = true
	}
	return lines
}

// NormalizePhrase lowercases and splits on whitespace/hyphens, joining with "-".
// "  Hello - WORLD " => "hello-world".
func NormalizePhrase(phrase string) string {
	phrase = strings.ToLower(phrase)
	fields := strings.FieldsFunc(phrase, func(r rune) bool {
		return r == '-' || unicode.IsSpace(r)
	})
	return strings.Join(fields, "-")
}

// PhraseHash returns the sha256 hex of a normalized phrase (the only form stored).
func PhraseHash(normalized string) string {
	sum := sha256.Sum256([]byte(normalized))
	return hex.EncodeToString(sum[:])
}

// SamplePhrase samples PhraseWords uniformly at random from the word list using
// crypto/rand and returns them joined with spaces.
func SamplePhrase() (string, error) {
	wordsN := big.NewInt(WordListSize)
	parts := make([]string, 0, PhraseWords)
	for i := 0; i < PhraseWords; i++ {
		n, err := rand.Int(rand.Reader, wordsN)
		if err != nil {
			return "", fmt.Errorf("pairing: sample phrase: %w", err)
		}
		parts = append(parts, words[int(n.Int64())])
	}
	return strings.Join(parts, " "), nil
}
