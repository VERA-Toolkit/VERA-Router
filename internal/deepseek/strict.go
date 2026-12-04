// SPDX-License-Identifier: Apache-2.0

package deepseek

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
)

// rejectDuplicateJSONKeys walks the JSON token stream and rejects any object
// that repeats a key. A duplicate key would let two readers of the same bytes
// disagree about a verified field (for example the model), so the managed
// dispatch path refuses such a request instead of validating one interpretation
// and forwarding another.
func rejectDuplicateJSONKeys(data []byte) error {
	type frame struct {
		isObj   bool
		keys    map[string]struct{}
		needKey bool
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var stack []frame
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		switch t := tok.(type) {
		case json.Delim:
			switch t {
			case '{':
				stack = append(stack, frame{isObj: true, keys: map[string]struct{}{}, needKey: true})
			case '[':
				stack = append(stack, frame{isObj: false})
			case '}', ']':
				stack = stack[:len(stack)-1]
				if len(stack) > 0 && stack[len(stack)-1].isObj {
					stack[len(stack)-1].needKey = true
				}
			}
		case string:
			top := len(stack) - 1
			if top >= 0 && stack[top].isObj {
				if stack[top].needKey {
					if _, dup := stack[top].keys[t]; dup {
						return fmt.Errorf("duplicate JSON key %q", t)
					}
					stack[top].keys[t] = struct{}{}
					stack[top].needKey = false
				} else {
					stack[top].needKey = true
				}
			}
		case json.Number, bool, nil:
			if top := len(stack) - 1; top >= 0 && stack[top].isObj {
				stack[top].needKey = true
			}
		}
	}
}
