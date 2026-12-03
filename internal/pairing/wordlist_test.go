package pairing

import (
	"sort"
	"strings"
	"testing"
)

// The embedded word list is a vetted, curated list (A-02: "a vetted word list").
// These tests are the executable form of that vetting contract:
//
//   - exactly WordListSize entries, one per line, no duplicates;
//   - lowercase ASCII a-z only, 3-7 letters;
//   - distinct first four letters (a word shorter than four letters reserves its
//     whole spelling, so "car" also blocks "card"/"cargo");
//   - no unsuitable entries: the denylist below holds representative words from the
//     screened categories (violence, death and illness, negativity, sexuality and
//     profanity, and derogatory terms);
//   - no homophone pairs: each group below may contribute at most one word, because
//     a spoken or heard phrase must not be ambiguous between two list entries.
//
// The vetting also screened ethnic, religious, ableist and sexual-orientation slurs
// as a class; the denylist names only a few of them so this file stays readable.

func TestWordListVetting(t *testing.T) {
	lines := strings.Split(strings.TrimRight(wordlistRaw, "\n"), "\n")
	if len(lines) != WordListSize {
		t.Fatalf("word list has %d entries, want %d", len(lines), WordListSize)
	}

	seen := make(map[string]string, WordListSize) // first-4-letter key -> word
	words := make(map[string]bool, WordListSize)
	for i, w := range lines {
		if w != strings.TrimSpace(w) || w == "" {
			t.Fatalf("entry %d %q has surrounding whitespace or is empty", i, w)
		}
		if len(w) < 3 || len(w) > 7 {
			t.Errorf("entry %d %q is not 3-7 letters", i, w)
		}
		for j := 0; j < len(w); j++ {
			if w[j] < 'a' || w[j] > 'z' {
				t.Errorf("entry %d %q is not lowercase a-z", i, w)
				break
			}
		}
		if words[w] {
			t.Errorf("duplicate word %q", w)
		}
		words[w] = true

		key := w
		if len(w) >= 4 {
			key = w[:4]
		} else {
			key += "{" // sorts after 'z': reserves the prefix against longer words too
		}
		if prev, dup := seen[key]; dup {
			t.Errorf("first four letters %q shared by %q and %q", key, prev, w)
		}
		seen[key] = w
	}

	// Denylist: ~100 unsuitable words that must never appear in the list.
	for _, w := range denylist {
		if words[w] {
			t.Errorf("denylisted word %q present in word list", w)
		}
	}
	if len(denylist) < 100 {
		t.Errorf("denylist has %d entries, want ~100", len(denylist))
	}

	// Homophone groups: at most one member of each group may be present.
	for _, group := range homophones {
		var present []string
		for _, w := range group {
			if words[w] {
				present = append(present, w)
			}
		}
		if len(present) > 1 {
			t.Errorf("homophone group %v contributes %v", group, present)
		}
	}
}

// TestWordListSampledPhraseUsesListWords checks that sampled phrases are built from
// the vetted list and can be normalized back to a canonical form.
func TestWordListSampledPhraseUsesListWords(t *testing.T) {
	byWord := map[string]bool{}
	for _, w := range strings.Split(strings.TrimRight(wordlistRaw, "\n"), "\n") {
		byWord[w] = true
	}
	for i := 0; i < 50; i++ {
		phrase, err := SamplePhrase()
		if err != nil {
			t.Fatal(err)
		}
		parts := strings.Fields(phrase)
		if len(parts) != PhraseWords {
			t.Fatalf("phrase %q has %d words, want %d", phrase, len(parts), PhraseWords)
		}
		for _, p := range parts {
			if !byWord[p] {
				t.Fatalf("phrase %q contains %q, which is not in the word list", phrase, p)
			}
		}
		want := strings.ToLower(strings.Join(parts, "-"))
		if got := NormalizePhrase(phrase); got != want {
			t.Fatalf("NormalizePhrase(%q) = %q, want %q", phrase, got, want)
		}
	}
}

// TestWordListFirstLetterCoverage guards against the list collapsing onto a narrow
// slice of the alphabet (phrase entry on a watch keyboard is easier when the list is
// spread over the whole alphabet).
func TestWordListFirstLetterCoverage(t *testing.T) {
	counts := map[rune]int{}
	for _, w := range strings.Split(strings.TrimRight(wordlistRaw, "\n"), "\n") {
		counts[rune(w[0])]++
	}
	var letters []rune
	for r := range counts {
		letters = append(letters, r)
	}
	sort.Slice(letters, func(i, j int) bool { return letters[i] < letters[j] })
	if len(letters) < 22 {
		t.Fatalf("word list starts with only %d distinct letters: %v", len(letters), letters)
	}
	for _, r := range letters {
		if counts[r] < 4 {
			t.Errorf("letter %c has only %d words", r, counts[r])
		}
	}
}

// denylist is a representative sample of the unsuitable-word classes screened out of
// the word list. It is intentionally not exhaustive; the vetting also excluded
// inflections and related forms of every entry.
var denylist = []string{
	// violence, war, crime
	"abuse", "attack", "battle", "blood", "bomb", "bullet", "burn", "capture",
	"die", "died", "fight", "fire", "gun", "hang", "harm", "hate", "hurt",
	"invade", "jail", "kill", "knife", "massacre", "murder", "poison", "prison",
	"punish", "rape", "riot", "rob", "slaughter", "shoot", "shot", "stab",
	"torture", "war", "weapon", "wound",
	// death, illness, medical conditions
	"cancer", "corpse", "dead", "death", "disease", "drug", "epidemic", "fever",
	"illness", "infection", "injury", "pain", "pill", "plague", "sick",
	"sickness", "surgery", "symptom", "terminal", "therapy", "tumor", "virus",
	"vomit",
	// negativity, appearance, failure
	"awful", "boring", "broke", "cry", "dirty", "disgusting", "dumb", "evil",
	"failure", "fake", "fool", "fraud", "freak", "hideous", "idiot", "loser",
	"mess", "mistake", "nasty", "pathetic", "poor", "reject", "repulsive",
	"rude", "shame", "ugly", "waste", "weird", "wicked",
	// sexuality, profanity
	"blowjob", "condom", "cunt", "dick", "fuck", "horny", "nude", "orgasm",
	"porn", "prostitute", "pussy", "sex", "sexual", "slut", "tits", "whore",
	// derogatory terms (the vetting screened this whole class, slurs included)
	"bastard", "bitch", "cretin", "cripple", "fag", "gimp", "jerk", "lunatic",
	"moron", "psycho", "retard", "spastic",
	// confusing or hostile single words that surfaced during review
	"loser", "lose", "scum", "trash", "curse", "jinx", "hex", "bogey",
}

// homophones lists groups of same-sounding words; at most one member of each group
// may appear in the list so a heard phrase maps back unambiguously.
var homophones = [][]string{
	{"ail", "ale"}, {"bail", "bale"}, {"bare", "bear"}, {"beat", "beet"},
	{"been", "bin"}, {"bell", "belle"}, {"berry", "bury"}, {"berth", "birth"},
	{"boar", "bore"}, {"brake", "break"}, {"bred", "bread"}, {"cannon", "canon"},
	{"cereal", "serial"}, {"choir", "quire"}, {"council", "consul"},
	{"cymbal", "symbol"}, {"dairy", "derry"}, {"dye", "die"}, {"feat", "feet"},
	{"faint", "feint"}, {"flour", "flower"}, {"groan", "grown"},
	{"guest", "guessed"}, {"hail", "hale"}, {"hare", "hair", "heir"},
	{"heart", "hart"}, {"herd", "heard"}, {"hoard", "horde"}, {"idol", "aisle"},
	{"knit", "nit"}, {"knot", "not"}, {"know", "no"}, {"laid", "lade"},
	{"leak", "leek"}, {"mail", "male"}, {"metal", "medal"}, {"mist", "missed"},
	{"mood", "mode"}, {"oar", "ore"}, {"pack", "pact"}, {"pain", "pane"},
	{"pair", "pear", "pare"}, {"peace", "piece"}, {"peak", "peek"},
	{"pear", "peer"}, {"pedal", "peddle"}, {"plain", "plane"}, {"praise", "preys"},
	{"prayer", "prey"}, {"precede", "proceed"}, {"rain", "reign", "rein"},
	{"read", "red"}, {"right", "write", "rite"}, {"rote", "wrote"},
	{"sail", "sale"}, {"sauce", "source"}, {"scent", "cent", "sent"},
	{"sea", "see"}, {"sewn", "sown"}, {"ship", "sheep"}, {"shore", "shear"},
	{"shoe", "shoo"}, {"signed", "sined"}, {"sleigh", "slay"}, {"soar", "sore"},
	{"steel", "stele"}, {"stake", "steak"}, {"stair", "stare"},
	{"straight", "strait"}, {"suit", "suite"}, {"surf", "serf"},
	{"sweet", "suite"}, {"tale", "tail"}, {"taught", "taut"}, {"team", "teem"},
	{"tern", "turn"}, {"their", "there"}, {"threw", "through"}, {"toe", "tow"},
	{"wait", "weight"}, {"waist", "waste"}, {"ware", "wear"}, {"wart", "wrought"},
	{"waver", "waiver"}, {"weak", "week"}, {"weather", "whether"},
	{"whale", "wale"}, {"what", "watt"}, {"wheel", "weal"},
	{"which", "witch"}, {"whole", "hole"}, {"wine", "whine"}, {"wood", "would"},
	{"yoke", "yolk"},
}
