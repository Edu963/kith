package llm

import "testing"

func TestDecodeJSONObject(t *testing.T) {
	type gate struct {
		Respond bool   `json:"respond"`
		Reason  string `json:"reason"`
	}
	for _, in := range []string{
		`{"respond": true, "reason": "a {question}"}`,
		"```json\n{\"respond\": true, \"reason\": \"a {question}\"}\n```",
		"Sure! Here is my answer:\n{\"respond\": true, \"reason\": \"a {question}\"}\nHope that helps.",
		"Thinking about {it}... {\"respond\": true, \"reason\": \"a {question}\"}",
	} {
		var g gate
		if err := DecodeJSONObject(in, &g); err != nil || !g.Respond || g.Reason != "a {question}" {
			t.Fatalf("%q → %+v %v", in, g, err)
		}
	}
	var g gate
	if err := DecodeJSONObject("I don't think so.", &g); err == nil {
		t.Fatal("want error for prose without JSON")
	}
}
