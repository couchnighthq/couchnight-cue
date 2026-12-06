package ask

import (
	"slices"
	"strings"
	"unicode"

	"github.com/couchnighthq/couchnight-cue/internal/profilestore"
)

// What a person does not want to watch, and how long Cue keeps it.
//
// Only explicit avoids remove titles: a genre the person said to leave out
// in this chat ("no horror"), or one the profile remembers. Moods and
// degrees ("not too scary") only guide the model's picks.
//
// A chat's avoids are saved on its conversation (profilestore
// Conversation.Avoid), so every later ask in the chat keeps them even when
// the model leaves them out of its reading.
//
// What the person asks now wins: a genre the ask wants is not avoided for
// this ask, even when the profile remembers it as one to avoid.
//
// Cue asks before it remembers. A lasting statement ("I never want horror",
// "I love heists") becomes a pending preference on the conversation
// (Conversation.Pending): a pending avoid leaves titles out of this chat, and
// a pending like guides the picks here. The reply asks whether to remember
// it, with the chips "Remember that" and "Just this time". Cue saves it to
// the profile's memory only after "Remember that". Cue offers each genre
// once per chat.
//
// When an ask overrides a remembered avoid, the reply also offers to forget
// it, with the chip "Forget it" (Conversation.OfferForget).

// Avoids is the hard list of genres to avoid for one ask, and the
// remembered names the ask overrode.
//
//	avoid      = (remembered ∪ chat ∪ said) − wants
//	overridden = remembered ∩ wants
//
// remembered is the profile's memory, chat the conversation's avoids, said
// the model's avoid_genres for this ask, and wants the model's genres for
// this ask before any liked genres are merged in. A name counts as wanted
// when it is one of wants or when one of wants is its TV pair: avoiding
// "Science Fiction" would also drop the wanted "Sci-Fi & Fantasy". Names
// repeat once, case ignored, spelled as first seen.
func Avoids(remembered, chat, said, wants []string) (avoid, overridden []string) {
	for _, list := range [][]string{remembered, chat, said} {
		for _, n := range list {
			n = strings.TrimSpace(n)
			if n == "" || containsFold(avoid, n) || containsFold(overridden, n) {
				continue
			}
			if !wanted(n, wants) {
				avoid = append(avoid, n)
			} else if containsFold(remembered, n) {
				overridden = append(overridden, n)
			}
		}
	}
	return avoid, overridden
}

// wanted reports whether avoiding name would block a genre in wants: name is
// one of wants, or one of wants is name's TV pair.
func wanted(name string, wants []string) bool {
	set := avoidSet([]string{name})
	return slices.ContainsFunc(wants, func(w string) bool { return set[strings.ToLower(strings.TrimSpace(w))] })
}

// withoutWanted returns a copy of list without the names wants overrides.
func withoutWanted(list, wants []string) []string {
	return slices.DeleteFunc(slices.Clone(list), func(n string) bool { return wanted(n, wants) })
}

// chatChange is what one ask changes in the profile's entry: its memory
// and its conversation's saved state. finish applies it inside the save, so
// it is applied to the entry as it is then, not as the ask first read it.
type chatChange struct {
	// avoid is the genres the ask said to leave out; they join the chat's
	// avoids.
	avoid []string
	// wants is the genres the ask wants. They leave the chat's avoids, so a
	// later ask in the chat does not leave them out again.
	wants []string
	// forget is the lasting preferences the person withdrew ("horror is fine
	// now"). They leave the memory, the pending ones and the chat's avoids
	// at once.
	forget profilestore.Memory
	// offer is the lasting preferences this ask stated that Cue has not
	// offered in this chat yet. They become pending, and the reply asks
	// whether to remember them.
	offer profilestore.Memory
	// overridden is the remembered genres to avoid that this ask wanted.
	// Cue offers to forget them.
	overridden []string
}

// apply makes the change to e's memory and to c, the conversation of the ask
// in e.
func (ch chatChange) apply(e *profilestore.Entry, c *profilestore.Conversation) {
	e.Memory.Apply(profilestore.Memory{}, ch.forget)
	c.Avoid = profilestore.AddNames(c.Avoid, ch.avoid)
	c.Avoid = profilestore.RemoveNames(withoutWanted(c.Avoid, ch.wants), ch.forget.AvoidGenres)
	p := &c.Pending
	p.AvoidGenres = profilestore.AddNames(p.AvoidGenres, ch.offer.AvoidGenres)
	p.AvoidGenres = profilestore.RemoveNames(withoutWanted(p.AvoidGenres, ch.wants), ch.forget.AvoidGenres)
	p.Likes = profilestore.RemoveNames(profilestore.AddNames(p.Likes, ch.offer.Likes), ch.forget.Likes)
	c.OfferForget = profilestore.RemoveNames(profilestore.AddNames(c.OfferForget, ch.overridden), ch.forget.AvoidGenres)
}

// Offerable returns the names in names that Cue may still offer to remember
// in conversation c: those not already in mem, pending in c, or declined in
// c with "Just this time". Case is ignored. c may be nil.
func Offerable(names, mem profilestore.Memory, c *profilestore.Conversation) profilestore.Memory {
	var pending, declined profilestore.Memory
	if c != nil {
		pending, declined = c.Pending, c.Declined
	}
	keep := func(list []string, skip ...[]string) []string {
		var out []string
		for _, n := range list {
			if !slices.ContainsFunc(skip, func(s []string) bool { return containsFold(s, n) }) && !containsFold(out, n) {
				out = append(out, n)
			}
		}
		return out
	}
	return profilestore.Memory{
		AvoidGenres: keep(names.AvoidGenres, mem.AvoidGenres, pending.AvoidGenres, declined.AvoidGenres),
		Likes:       keep(names.Likes, mem.Likes, pending.Likes, declined.Likes),
	}
}

func isEmpty(m profilestore.Memory) bool { return len(m.AvoidGenres) == 0 && len(m.Likes) == 0 }

// Chip is the text of a suggestion chip that answers Cue's question. The web
// app sends a chip's text as an ordinary ask in the same conversation.
type Chip string

// Chips that answer Cue's question.
const (
	// ChipRemember saves the chat's pending preferences to the profile's
	// memory.
	ChipRemember Chip = "Remember that"
	// ChipJustThisTime keeps the pending preferences for this chat only: Cue
	// stops offering them here, and the chat's avoids stay.
	ChipJustThisTime Chip = "Just this time"
	// ChipForget removes from memory the remembered avoids that asks in this
	// chat overrode.
	ChipForget Chip = "Forget it"
)

// Fixed replies about remembering.
const (
	replyNothingWaiting = "There's nothing waiting for an answer."
	replyNotSaved       = "I couldn't save that just now. Try again in a moment."
	replyJustThisTime   = "Okay, only for this chat."
)

// ChipOf reports which chip text is. Case, repeated spaces and punctuation at
// the end are ignored, so "remember that!" is ChipRemember.
func ChipOf(text string) (Chip, bool) {
	t := strings.TrimRightFunc(strings.Join(strings.Fields(text), " "), func(r rune) bool { return unicode.IsPunct(r) || unicode.IsSpace(r) })
	for _, c := range chips {
		if strings.EqualFold(t, string(c)) {
			return c, true
		}
	}
	return "", false
}

var chips = []Chip{ChipRemember, ChipJustThisTime, ChipForget}

// waiting reports whether conversation c holds something chip answers.
func (chip Chip) waiting(c *profilestore.Conversation) bool {
	if c == nil {
		return false
	}
	if chip == ChipForget {
		return len(c.OfferForget) > 0
	}
	return !isEmpty(c.Pending)
}

// resolve answers chip in conversation c of e and returns Cue's reply. The
// caller has checked that chip is waiting in c.
func (chip Chip) resolve(e *profilestore.Entry, c *profilestore.Conversation) string {
	if chip == ChipForget {
		reply := "Done. I'll stop leaving out " + joinNames(c.OfferForget, "and") + "."
		// Memory only: a genre still in c.Avoid came from a later "no
		// horror" in this chat, since the ask that wanted it removed it.
		e.Memory.Apply(profilestore.Memory{}, profilestore.Memory{AvoidGenres: c.OfferForget})
		c.OfferForget = nil
		return reply
	}
	reply := replyJustThisTime
	if chip == ChipRemember {
		reply = "Got it. I'll remember that " + preferenceClause(c.Pending) + "."
		e.Memory.Apply(c.Pending, profilestore.Memory{})
	} else {
		c.Declined.AvoidGenres = profilestore.AddNames(c.Declined.AvoidGenres, c.Pending.AvoidGenres)
		c.Declined.Likes = profilestore.AddNames(c.Declined.Likes, c.Pending.Likes)
	}
	c.Pending = profilestore.Memory{}
	return reply
}

// chipsFor is the chips that answer what waits in c, in a fixed order.
func chipsFor(c *profilestore.Conversation) []string {
	var out []string
	for _, chip := range chips {
		if chip.waiting(c) {
			out = append(out, string(chip))
		}
	}
	return out
}

// offerSentence asks whether to remember m:
// "Want me to remember that you never want Horror?"
func offerSentence(m profilestore.Memory) string {
	return "Want me to remember that " + preferenceClause(m) + "?"
}

// forgetSentence offers to forget the remembered avoids names:
// "You asked me to always leave out Horror. Want me to forget that?"
func forgetSentence(names []string) string {
	return "You asked me to always leave out " + joinNames(names, "and") + ". Want me to forget that?"
}

// preferenceClause words m: "you never want Horror or Thriller and that you
// like Comedy".
func preferenceClause(m profilestore.Memory) string {
	var parts []string
	if len(m.AvoidGenres) > 0 {
		parts = append(parts, "you never want "+joinNames(m.AvoidGenres, "or"))
	}
	if len(m.Likes) > 0 {
		parts = append(parts, "you like "+joinNames(m.Likes, "and"))
	}
	return strings.Join(parts, " and that ")
}

// joinNames joins names as "A", "A or B" or "A, B or C".
func joinNames(names []string, conj string) string {
	if len(names) <= 1 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " " + conj + " " + names[len(names)-1]
}
