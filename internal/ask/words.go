package ask

import (
	"strings"
	"unicode"
)

// stopWords are words of an ask that say nothing about which title is
// meant: function words, words of asking, and words for media in general.
// A word fallback answer keeps only titles that hold one of the other words.
var stopWords = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`
		a an the and or but nor so of to in on at by for from with without into onto about over under
		as than then that this these those there here it its it's is are was were be been being am
		do does did doing done have has had having will would shall should can could may might must
		i me my mine we us our you your yours he him his she her they them their what which who whom
		whose when where why how all any some no not none only just very really too also more most
		less least much many few lot lots one ones other another something anything nothing everything
		someone anyone thing things stuff kind sort type
		please thanks thank hi hey hello ok okay yes yeah yep nope well like want wanna need get got
		give show shows find look looking see seen watch watched watching play playing put let lets
		tonight today now right maybe again
		movie movies film films series tv episode episodes season seasons title titles
		recent recently released release new newest latest old older good best great top
		dont doesnt didnt isnt arent wasnt cant wont im ive id youre thats whats
		mean meant`) {
		stopWords[w] = true
	}
}

// words splits s into lowercase runs of letters and digits; an apostrophe
// inside a word is dropped, so "don't" is "dont".
func words(s string) []string {
	s = strings.NewReplacer("'", "", "’", "").Replace(strings.ToLower(s))
	return strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

// AskWords returns the words of an ask that could name a title: every word
// that is not a stop word and is longer than one letter (a number of any
// length counts), without repeats.
func AskWords(ask string) []string {
	var out []string
	for _, w := range words(ask) {
		if stopWords[w] || (len([]rune(w)) < 2 && !unicode.IsDigit([]rune(w)[0])) {
			continue
		}
		if !containsWord(out, w) {
			out = append(out, w)
		}
	}
	return out
}

// TitleHasAskWord reports whether title holds one of askWords as a whole
// word. A plural "s" is ignored on both sides, so "dragons" matches "How to
// Train Your Dragon".
func TitleHasAskWord(title string, askWords []string) bool {
	for _, tw := range words(title) {
		for _, aw := range askWords {
			if tw == aw || singular(tw) == singular(aw) {
				return true
			}
		}
	}
	return false
}

func singular(w string) string {
	if len(w) > 3 && strings.HasSuffix(w, "s") && !strings.HasSuffix(w, "ss") {
		return w[:len(w)-1]
	}
	return w
}

func containsWord(list []string, w string) bool {
	for _, x := range list {
		if x == w {
			return true
		}
	}
	return false
}
