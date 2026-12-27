// Package jsonc strips JSON-with-comments syntax (line/block comments and trailing commas)
// so configuration files written by agent CLIs can be decoded with encoding/json.
package jsonc

import (
	"bytes"
	"errors"
)

// Strip returns a copy of data with // and /* */ comments outside strings removed and
// trailing commas before '}' or ']' dropped. Whitespace and string contents are preserved.
// Comments are replaced with whitespace so adjacent tokens cannot merge into a new valid value.
// An unterminated block comment is an error.
func Strip(data []byte) ([]byte, error) {
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	out := make([]byte, 0, len(data))
	inString, escaped := false, false
	for i := 0; i < len(data); i++ {
		c := data[i]
		if inString {
			out = append(out, c)
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				inString = false
			}
			continue
		}
		if c == '"' {
			inString = true
			out = append(out, c)
			continue
		}
		if c == '/' && i+1 < len(data) && data[i+1] == '/' {
			i += 2
			for i < len(data) && data[i] != '\n' && data[i] != '\r' {
				i++
			}
			if i < len(data) {
				if data[i] == '\r' && i+1 < len(data) && data[i+1] == '\n' {
					// Keep CRLF as a line break for the outer loop's i++.
					i++
					out = append(out, '\r', '\n')
					continue
				}
				out = append(out, data[i])
			}
			continue
		}
		if c == '/' && i+1 < len(data) && data[i+1] == '*' {
			i += 2
			closed := false
			for i+1 < len(data) {
				if data[i] == '*' && data[i+1] == '/' {
					i += 2
					closed = true
					break
				}
				i++
			}
			if !closed {
				return nil, errors.New("unterminated block comment")
			}
			out = append(out, ' ')
			i-- // the outer loop's i++ moves past the closing '/'
			continue
		}
		out = append(out, c)
	}
	return dropTrailingCommas(out), nil
}

func dropTrailingCommas(data []byte) []byte {
	out := make([]byte, 0, len(data))
	inString, escaped := false, false
	for i := 0; i < len(data); i++ {
		c := data[i]
		if inString {
			out = append(out, c)
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				inString = false
			}
			continue
		}
		if c == '"' {
			inString = true
			out = append(out, c)
			continue
		}
		if c == ',' {
			j := i + 1
			for j < len(data) && (data[j] == ' ' || data[j] == '\t' || data[j] == '\r' || data[j] == '\n') {
				j++
			}
			if j < len(data) && (data[j] == '}' || data[j] == ']') {
				continue
			}
		}
		out = append(out, c)
	}
	return out
}
