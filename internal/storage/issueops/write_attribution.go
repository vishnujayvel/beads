package issueops

import (
	"context"
	"encoding/json"
)

// WriteAttribution says how a write was made, beside the actor who owns it
// (prototype for GH#6880 and GH#7371). It is recorded on events-journal rows
// and is read by nothing that decides ownership: claim, assignee and the close
// guard keep reading the actor alone.
type WriteAttribution struct {
	// Via names the tool that made the write on the actor's behalf, such as
	// an agent a person launched ("claude-code").
	Via string `json:"via,omitempty"`
	// ActorSource says where the actor value came from: flag, env, config,
	// git or user. "git" and "user" are fallbacks, not assertions.
	ActorSource string `json:"actor_source,omitempty"`
}

// maxViaLen caps Via: it is a tool name, never free text.
const maxViaLen = 64

// IsZero reports whether a records nothing.
func (a WriteAttribution) IsZero() bool { return a == WriteAttribution{} }

type writeAttributionKey struct{}

// WithWriteAttribution returns ctx carrying a for every journaled write made
// under it. The CLI sets it once per command, so no write path has to pass it
// along by hand.
func WithWriteAttribution(ctx context.Context, a WriteAttribution) context.Context {
	return context.WithValue(ctx, writeAttributionKey{}, a)
}

// WriteAttributionFrom returns the attribution ctx carries, if any.
func WriteAttributionFrom(ctx context.Context) (WriteAttribution, bool) {
	a, ok := ctx.Value(writeAttributionKey{}).(WriteAttribution)
	return a, ok
}

// writeAttributionJSON is the write_context column value for ctx: nil (SQL NULL)
// when ctx carries no attribution or an empty one.
func writeAttributionJSON(ctx context.Context) (any, error) {
	a, ok := WriteAttributionFrom(ctx)
	if !ok || a.IsZero() {
		return nil, nil
	}
	if len(a.Via) > maxViaLen {
		a.Via = a.Via[:maxViaLen]
	}
	b, err := json.Marshal(a)
	if err != nil {
		return nil, err
	}
	return string(b), nil
}
