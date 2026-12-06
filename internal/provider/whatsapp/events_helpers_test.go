package whatsapp

import (
	"fmt"

	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

// evConnected is a reusable Connected event value.
var evConnected = events.Connected{}

func newPairSuccess(jid types.JID) *events.PairSuccess {
	return &events.PairSuccess{ID: jid, Platform: "android"}
}

func newLoggedOut() *events.LoggedOut           { return &events.LoggedOut{} }
func newStreamReplaced() *events.StreamReplaced { return &events.StreamReplaced{} }

func sprint(v any) string { return fmt.Sprintf("%v %+v %#v", v, v, v) }
