package glagol

import (
	"encoding/json"
	"testing"
)

func FuzzGlagolMessageDecode(f *testing.F) {
	// Seed corpus with valid and edge-case Glagol JSON payloads
	seeds := [][]byte{
		[]byte(`{"conversationToken":"token","id":"123","sentTime":1793092954000,"payload":{"command":"softwareVersion"}}`),
		[]byte(`{"conversationToken":"","id":"456","payload":{"command":"setVolume","volume":0.5}}`),
		[]byte(`{"id":"789","status":"ok","softwareVersion":"0.369.1.24"}`),
		[]byte(`{"state":{"aliceState":"idle","volume":0.8,"playing":false}}`),
		[]byte(`{}`),
		[]byte(`{"payload":null}`),
		[]byte(`{"conversationToken":">y0__fake"}`),
		[]byte(`{"volume": -1.0}`),
		[]byte(`{"volume": 100.0}`),
	}

	for _, seed := range seeds {
		f.Add(seed)
	}

	f.Fuzz(func(t *testing.T, data []byte) {
		// 1. Unmarshal as incoming Request
		var req struct {
			Token   string  `json:"conversationToken"`
			ID      string  `json:"id"`
			Sent    int64   `json:"sentTime"`
			Payload Command `json:"payload"`
		}
		_ = json.Unmarshal(data, &req)

		// 2. Unmarshal as server Reply
		var rep reply
		_ = json.Unmarshal(data, &rep)
		_ = rep.matchID()

		// 3. Unmarshal as State Broadcast
		var st struct {
			State State `json:"state"`
		}
		_ = json.Unmarshal(data, &st)
	})
}
