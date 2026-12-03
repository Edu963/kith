package llm

import (
	"encoding/json"
	"errors"
	"strings"
)

// ErrNoJSON means no JSON object could be found in model output.
var ErrNoJSON = errors.New("no JSON object in model output")

// DecodeJSONObject decodes the JSON object in a model's answer into v. It
// accepts a bare object, one wrapped in a Markdown code fence, or one
// surrounded by prose, which smaller self-hosted models often add even when
// asked not to. The first complete, valid object wins.
func DecodeJSONObject(text string, v any) error {
	text = strings.TrimSpace(text)
	if err := json.Unmarshal([]byte(text), v); err == nil {
		return nil
	}
	for start := strings.IndexByte(text, '{'); start >= 0; {
		dec := json.NewDecoder(strings.NewReader(text[start:]))
		var raw json.RawMessage
		if dec.Decode(&raw) == nil {
			if err := json.Unmarshal(raw, v); err == nil {
				return nil
			}
		}
		next := strings.IndexByte(text[start+1:], '{')
		if next < 0 {
			break
		}
		start += 1 + next
	}
	return ErrNoJSON
}
