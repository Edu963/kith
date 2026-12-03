package llm

import (
	"encoding/json"
	"strings"
)

// Some self-hosted models (Llama 3.x on Ollama among them) sometimes write a
// tool call as plain JSON text instead of using the API's tool_calls field:
//
//	{"name": "get_weather", "parameters": {"city": "Paris"}}
//
// Shown as-is, that JSON would be posted to the room as the answer. The
// OpenAI client therefore holds back answers that start like JSON while
// tools are offered, and converts the answer into tool calls when the whole
// text is one call (or a list of calls) to offered tools. Anything else is
// released unchanged at the end of the stream.

const pythonTag = "<|python_tag|>" // Llama 3.x built-in tool-call marker

// toolTextDecision is the sniffer's verdict on the start of an answer.
type toolTextDecision int

const (
	undecided   toolTextDecision = iota
	holdBack                     // looks like JSON: keep it until the end
	passThrough                  // ordinary text: stream it
)

// sniffToolText decides from the answer so far whether it may be a tool
// call written as text.
func sniffToolText(acc string) toolTextDecision {
	t := strings.TrimLeft(acc, " \t\r\n")
	switch {
	case t == "":
		return undecided
	case strings.HasPrefix(t, "{"), strings.HasPrefix(t, "["), strings.HasPrefix(t, pythonTag):
		return holdBack
	case strings.HasPrefix(pythonTag, t):
		return undecided
	case strings.HasPrefix(t, "```"):
		rest := t[3:]
		nl := strings.IndexByte(rest, '\n')
		if nl < 0 {
			if len(rest) > 12 {
				return passThrough
			}
			return undecided
		}
		if lang := strings.TrimSpace(rest[:nl]); lang != "" && lang != "json" {
			return passThrough
		}
		body := strings.TrimLeft(rest[nl+1:], " \t\r\n")
		switch {
		case body == "":
			return undecided
		case strings.HasPrefix(body, "{"), strings.HasPrefix(body, "["):
			return holdBack
		}
		return passThrough
	case strings.HasPrefix("```", t):
		return undecided
	}
	return passThrough
}

type textToolCall struct {
	Name       string          `json:"name"`
	Parameters json.RawMessage `json:"parameters"`
	Arguments  json.RawMessage `json:"arguments"`
}

// parseTextToolCalls returns the tool calls when the whole of text is one
// call or a list of calls to offered tools, and nil otherwise.
func parseTextToolCalls(text string, offered map[string]bool) []Block {
	t := strings.TrimSpace(text)
	t = strings.TrimSpace(strings.TrimPrefix(t, pythonTag))
	if strings.HasPrefix(t, "```") {
		t = strings.TrimPrefix(strings.TrimPrefix(t, "```json"), "```")
		t = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(t), "```"))
	}
	var calls []textToolCall
	if strings.HasPrefix(t, "[") {
		if json.Unmarshal([]byte(t), &calls) != nil {
			return nil
		}
	} else {
		var one textToolCall
		if json.Unmarshal([]byte(t), &one) != nil {
			return nil
		}
		calls = []textToolCall{one}
	}
	if len(calls) == 0 {
		return nil
	}
	var out []Block
	for i, c := range calls {
		if !offered[c.Name] {
			return nil
		}
		args := c.Parameters
		if len(args) == 0 {
			args = c.Arguments
		}
		// Some models encode the arguments as a JSON string.
		var s string
		if json.Unmarshal(args, &s) == nil {
			args = json.RawMessage(s)
		}
		if len(args) == 0 || string(args) == "null" {
			args = json.RawMessage("{}")
		}
		var obj map[string]any
		if json.Unmarshal(args, &obj) != nil {
			return nil
		}
		out = append(out, Block{Type: BlockToolUse, ToolUseID: textCallID(i), ToolName: c.Name, Input: args})
	}
	return out
}

func textCallID(i int) string { return "call_text_" + string(rune('a'+i%26)) }
