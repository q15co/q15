package proxy

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/q15co/q15/libs/proxy-contract/policy"
)

// A slot includes the JSON quotes. All bytes outside it, including multipart
// boundaries, filenames, number formatting and other parts, stay untouched.
type tokenSlot struct {
	start, end int
	value      string
}

func (s tokenSlot) replace(body []byte, value string) []byte {
	out := make([]byte, 0, len(body)-(s.end-s.start)+len(value)+2)
	out = append(out, body[:s.start]...)
	out = append(out, '"')
	out = append(out, value...)
	out = append(out, '"')
	return append(out, body[s.end:]...)
}

// A missing field is valid in intermediate responses. Duplicate keys along
// the selected path are ambiguous even if one of them has a valid token.
func jsonTokenSlot(data []byte, field string) (tokenSlot, bool) {
	if !utf8.Valid(data) || !json.Valid(data) {
		return tokenSlot{}, false
	}
	offset := 0
	for name := range strings.SplitSeq(field, ".") {
		dec := json.NewDecoder(bytes.NewReader(data))
		first, err := dec.Token()
		if err != nil || first != json.Delim('{') {
			return tokenSlot{}, false
		}
		var start, end int
		var raw json.RawMessage
		for dec.More() {
			key, err := dec.Token()
			if err != nil || dec.Decode(&raw) != nil {
				return tokenSlot{}, false
			}
			if key != name {
				continue
			}
			if end != 0 {
				return tokenSlot{}, false
			}
			end = int(dec.InputOffset())
			start = end - len(raw)
		}
		if end == 0 {
			return tokenSlot{}, true
		}
		offset += start
		data = data[start:end]
		if bytes.Equal(data, []byte("null")) {
			return tokenSlot{}, true
		}
	}
	var value string
	if json.Unmarshal(data, &value) != nil {
		return tokenSlot{}, false
	}
	return tokenSlot{offset, offset + len(data), value}, true
}

func requestTokenSlot(body []byte, headers http.Header, use policy.TokenUse) (tokenSlot, bool) {
	if len(bodyCodings(headers)) != 0 || headers.Get("Content-Transfer-Encoding") != "" {
		return tokenSlot{}, false
	}
	kind, params, err := mime.ParseMediaType(headers.Get("Content-Type"))
	if err != nil {
		return tokenSlot{}, false
	}
	if use.Part == "" {
		if !isJSON(kind) {
			return tokenSlot{}, false
		}
		return jsonTokenSlot(body, use.Field)
	}
	if kind != "multipart/form-data" || params["boundary"] == "" {
		return tokenSlot{}, false
	}
	reader := multipart.NewReader(bytes.NewReader(body), params["boundary"])
	var slot tokenSlot
	for i := 0; i <= maxReviewParts; i++ {
		part, err := reader.NextRawPart()
		if err == io.EOF {
			return slot, slot.value != ""
		}
		if err != nil {
			return tokenSlot{}, false
		}
		if part.FormName() != use.Part {
			continue
		}
		if slot.value != "" || part.Header.Get("Content-Transfer-Encoding") != "" ||
			part.Header.Get("Content-Encoding") != "" ||
			part.Header.Get("Content-Length") != "" ||
			len(part.Header.Values("Content-Disposition")) != 1 {
			return tokenSlot{}, false
		}
		data, err := io.ReadAll(part)
		if err != nil {
			return tokenSlot{}, false
		}
		local, ok := jsonTokenSlot(data, use.Field)
		if !ok || local.value == "" {
			return tokenSlot{}, false
		}
		// NextRawPart preserves the exact bytes. Only accept an unambiguous
		// occurrence of this part in the original wire buffer.
		base := bytes.Index(body, data)
		if base < 0 || bytes.LastIndex(body, data) != base {
			return tokenSlot{}, false
		}
		slot = tokenSlot{base + local.start, base + local.end, local.value}
	}
	return tokenSlot{}, false
}
