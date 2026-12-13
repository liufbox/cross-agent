package probe

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCrossPlatformConversationMatrix(t *testing.T) {
	x := newHarness(t)
	platforms := []string{"codex", "claude", "antigravity"}
	natives := map[string]string{
		"codex":       "523e4567-e89b-42d3-a456-426614174001",
		"claude":      "623e4567-e89b-42d3-a456-426614174002",
		"antigravity": "723e4567-e89b-42d3-a456-426614174003",
	}
	bindings := make(map[string]string, len(platforms))
	adapters := make(map[string]string, len(platforms))
	var callNumber int
	nextCallID := func() string {
		callNumber++
		return fmt.Sprintf("matrix-call-%d", callNumber)
	}
	for _, platform := range platforms {
		binding := x.bind(platform, natives[platform])
		bindings[platform] = binding
		challenge := x.call("POST", "/v1/challenge", "admin-secret", map[string]string{"binding": binding})
		var cv struct {
			Challenge string `json:"challenge"`
		}
		if challenge.Code != 200 || json.Unmarshal(challenge.Body.Bytes(), &cv) != nil || cv.Challenge == "" {
			t.Fatalf("challenge %s: %d %s", platform, challenge.Code, challenge.Body)
		}
		adapter := x.call("POST", "/v1/adapter", "admin-secret", map[string]string{"platform": platform, "binding": binding})
		var av struct {
			Token string `json:"token"`
		}
		if adapter.Code != 200 || json.Unmarshal(adapter.Body.Bytes(), &av) != nil || av.Token == "" {
			t.Fatalf("adapter %s: %d %s", platform, adapter.Code, adapter.Body)
		}
		adapters[binding] = av.Token
		if ack := matrixSession(t, x, adapters, natives, binding, "ack", map[string]any{"challenge": cv.Challenge}, nextCallID()); ack.Code != 200 {
			t.Fatalf("probe ACK %s: %d %s", platform, ack.Code, ack.Body)
		}
	}

	var previousMain string

	for _, mainPlatform := range platforms {
		main := bindings[mainPlatform]
		if promoted := x.call("POST", "/v1/main", "admin-secret", map[string]string{"binding": main}); promoted.Code != 200 {
			t.Fatalf("promote %s: %d %s", mainPlatform, promoted.Code, promoted.Body)
		}
		if previousMain != "" {
			// Changing the project main invalidates the previous controller's authority.
			if status := matrixSession(t, x, adapters, natives, bindings[previousMain], "status", map[string]any{}, nextCallID()); status.Code < 400 {
				t.Fatalf("old main %s retained status access after role switch", previousMain)
			}
			target := bindings[mainPlatform]
			if send := matrixSession(t, x, adapters, natives, bindings[previousMain], "send", map[string]any{"target": target, "text": "stale main must not send"}, nextCallID()); send.Code < 400 {
				t.Fatalf("old main %s retained send access after role switch", previousMain)
			}
		}
		for _, workerPlatform := range platforms {
			if workerPlatform == mainPlatform {
				continue
			}
			worker := bindings[workerPlatform]
			pair := mainPlatform + "->" + workerPlatform

			deliverAndAck := func(toPlatform, sender, op string, payload map[string]any, ref, kind string) string {
				t.Helper()
				payload["target"] = bindings[toPlatform]
				payload["text"] = pair + " " + op
				if ref != "" {
					payload["ref"] = ref
				}
				created := matrixSession(t, x, adapters, natives, sender, op, payload, nextCallID())
				if created.Code != 200 {
					t.Fatalf("%s %s: %d %s", pair, op, created.Code, created.Body)
				}
				id := decodeID(t, created)
				delivery := x.call("POST", "/v1/next", adapters[bindings[toPlatform]], map[string]string{"platform": toPlatform, "binding": bindings[toPlatform]})
				if delivery.Code != 200 {
					t.Fatalf("%s %s /next: %d %s", pair, op, delivery.Code, delivery.Body)
				}
				var got struct {
					ID       string `json:"id"`
					Binding  string `json:"binding"`
					NativeID string `json:"native_id"`
					From     string `json:"from"`
					Text     string `json:"text"`
				}
				if err := json.Unmarshal(delivery.Body.Bytes(), &got); err != nil {
					t.Fatalf("decode %s delivery: %v", op, err)
				}
				if got.ID != id || got.Binding != bindings[toPlatform] || got.NativeID != natives[toPlatform] || got.From != sender || !strings.Contains(got.Text, "type="+kind) || !strings.Contains(got.Text, "ref="+ref) || !strings.Contains(got.Text, "from="+sender) {
					t.Fatalf("wrong %s route/payload: %+v; want id=%s binding=%s native=%s sender=%s kind=%s ref=%s", op, got, id, bindings[toPlatform], natives[toPlatform], sender, kind, ref)
				}
				// An adapter's delivery result is evidence of an attempt, not the transport ACK.
				result := x.call("POST", "/v1/result", adapters[bindings[toPlatform]], map[string]string{"id": id, "state": "ATTEMPTED"})
				if result.Code != 200 {
					t.Fatalf("%s result: %d %s", op, result.Code, result.Body)
				}
				if acked := matrixMessageAcked(t, x, id); acked {
					t.Fatalf("delivery result incorrectly ACKed %s", id)
				}
				ack := matrixSession(t, x, adapters, natives, bindings[toPlatform], "ack", map[string]any{"ref": id}, nextCallID())
				if ack.Code != 200 {
					t.Fatalf("transport ACK %s: %d %s", id, ack.Code, ack.Body)
				}
				if !matrixMessageAcked(t, x, id) {
					t.Fatalf("transport ACK did not mark %s acknowledged", id)
				}
				return id
			}

			sent := deliverAndAck(workerPlatform, main, "send", map[string]any{}, "", "SEND")
			asked := deliverAndAck(mainPlatform, worker, "ask", map[string]any{}, sent, "ASK")
			replied := deliverAndAck(workerPlatform, main, "reply", map[string]any{}, asked, "REPLY")
			reported := deliverAndAck(mainPlatform, worker, "report", map[string]any{}, replied, "REPORT")
			_ = deliverAndAck(workerPlatform, main, "accept", map[string]any{}, reported, "ACCEPT")
		}
		previousMain = mainPlatform
	}
}

func matrixSession(t *testing.T, x *harness, adapters, natives map[string]string, binding, op string, payload map[string]any, callID string) *httptest.ResponseRecorder {
	t.Helper()
	identity := x.bindings[binding]
	if identity.platform == "antigravity" {
		ticket := x.call("POST", "/v1/ticket", adapters[binding], map[string]string{
			"native_id": natives[identity.platform], "op": op, "call_id": callID,
		})
		var tv struct {
			Ticket string `json:"ticket"`
		}
		if ticket.Code != 200 || json.Unmarshal(ticket.Body.Bytes(), &tv) != nil || tv.Ticket == "" {
			t.Fatalf("issue Antigravity %s ticket: %d %s", op, ticket.Code, ticket.Body)
		}
		payload["ticket"] = tv.Ticket
		payload["native_id"] = nil // The hook's one-use ticket carries runtime identity.
	}
	return x.session(binding, op, payload)
}

func matrixMessageAcked(t *testing.T, x *harness, id string) bool {
	t.Helper()
	inspect := x.call("POST", "/v1/inspect", "admin-secret", map[string]string{"project": project})
	if inspect.Code != 200 {
		t.Fatalf("inspect project: %d %s", inspect.Code, inspect.Body)
	}
	var summary struct {
		Messages []struct {
			ID    string `json:"id"`
			Acked bool   `json:"acked"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(inspect.Body.Bytes(), &summary); err != nil {
		t.Fatalf("decode inspect: %v", err)
	}
	for _, message := range summary.Messages {
		if message.ID == id {
			return message.Acked
		}
	}
	t.Fatalf("message %s absent from inspect", id)
	return false
}
