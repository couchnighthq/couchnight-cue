package profilestore

// Behavior is how Cue talks to one profile. The profile sets it in the
// CouchNight app. An empty field was never saved and reads as its default.
// Personality and look join here later.
type Behavior struct {
	// Chattiness is "brief", "normal" or "chatty". It is plain text, so this
	// package does not import the settings package; readers check it with
	// settings.ParseChattiness.
	Chattiness string `json:"chattiness,omitempty"`
}
