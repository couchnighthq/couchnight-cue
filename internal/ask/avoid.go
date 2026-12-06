package ask

import (
	"slices"
	"strings"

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
	// now"). They leave the memory and the chat's avoids at once.
	forget profilestore.Memory
}

// apply makes the change to e's memory and to c, the conversation of the ask
// in e.
func (ch chatChange) apply(e *profilestore.Entry, c *profilestore.Conversation) {
	e.Memory.Apply(profilestore.Memory{}, ch.forget)
	c.Avoid = profilestore.AddNames(c.Avoid, ch.avoid)
	c.Avoid = profilestore.RemoveNames(withoutWanted(c.Avoid, ch.wants), ch.forget.AvoidGenres)
}
