package proxy

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// A slot includes the JSON quotes. All bytes outside it, including multipart
// boundaries, filenames, number formatting and other parts, stay untouched.
type tokenSlot struct {
	start, end         int
	value, field, part string
}

func (s tokenSlot) replace(body []byte, value string) []byte {
	out := make([]byte, 0, len(body)-(s.end-s.start)+len(value)+2)
	out = append(out, body[:s.start]...)
	out = append(out, '"')
	out = append(out, value...)
	out = append(out, '"')
	return append(out, body[s.end:]...)
}

var fieldName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

type tokenScanner struct {
	data  []byte
	dec   *json.Decoder
	slots []tokenSlot
}

// Decode keys and strings, but keep wire offsets so that only the matching
// string is replaced. Ambiguous keys cannot describe an authorization scope.
func jsonTokenSlots(data []byte) ([]tokenSlot, tokenRejection) {
	if !utf8.Valid(data) || !json.Valid(data) {
		return nil, "invalid_json"
	}
	if !bytes.ContainsAny(data, ".\\") {
		return nil, ""
	}
	scan := tokenScanner{data: data, dec: json.NewDecoder(bytes.NewReader(data))}
	scan.dec.UseNumber()
	if !scan.walk("", 0) {
		return nil, "unsafe_token_shape"
	}
	return scan.slots, ""
}

func (s *tokenScanner) walk(path string, depth int) bool {
	if depth > 64 {
		return false
	}
	start := int(s.dec.InputOffset())
	value, err := s.dec.Token()
	if err != nil {
		return false
	}
	switch v := value.(type) {
	case json.Delim:
		var seen map[string]bool
		if v == '{' {
			seen = make(map[string]bool)
		}
		for i := 0; s.dec.More(); i++ {
			field := path
			if v == '{' {
				raw, err := s.dec.Token()
				name, ok := raw.(string)
				if err != nil || !ok || seen[name] || containsCompactToken([]byte(name)) {
					return false
				}
				seen[name] = true
				if !fieldName.MatchString(name) || field == "?" {
					field = "?"
				} else {
					if field != "" {
						field += "."
					}
					field += name
				}
			} else if field != "?" {
				field += "[" + strconv.Itoa(i) + "]"
			}
			if !s.walk(field, depth+1) {
				return false
			}
		}
		_, err = s.dec.Token()
		return err == nil
	case string:
		if !containsCompactToken([]byte(v)) {
			return true
		}
		if path == "" || path == "?" || len(path) > 256 || len(s.slots) >= 16 {
			return false
		}
		end := int(s.dec.InputOffset())
		quote := bytes.IndexByte(s.data[start:end], '"')
		if quote < 0 {
			return false
		}
		s.slots = append(s.slots, tokenSlot{start: start + quote, end: end, value: v, field: path})
	}
	return true
}

func aliasSlot(data []byte) (tokenSlot, bool) {
	slots, problem := jsonTokenSlots(data)
	if problem == "" {
		for _, slot := range slots {
			if strings.HasPrefix(slot.value, aliasPrefix) &&
				string(data[slot.start+1:slot.end-1]) == slot.value {
				return slot, true
			}
		}
	}
	return tokenSlot{}, false
}

func requestTokenSlot(body []byte, headers http.Header) (tokenSlot, bool) {
	if len(bodyCodings(headers)) != 0 || headers.Get("Content-Transfer-Encoding") != "" ||
		bytes.Count(body, []byte(aliasPrefix)) != 1 {
		return tokenSlot{}, false
	}
	kind, params, err := mime.ParseMediaType(headers.Get("Content-Type"))
	if err != nil {
		return tokenSlot{}, false
	}
	if isJSON(kind) {
		return aliasSlot(body)
	}
	if kind != "multipart/form-data" || params["boundary"] == "" {
		return tokenSlot{}, false
	}
	reader := multipart.NewReader(bytes.NewReader(body), params["boundary"])
	var slot tokenSlot
	counts := make(map[string]int)
	for i := 0; i <= maxReviewParts; i++ {
		part, err := reader.NextRawPart()
		if err == io.EOF {
			return slot, slot.value != "" && counts[slot.part] == 1
		}
		if err != nil || i == maxReviewParts {
			return tokenSlot{}, false
		}
		name := part.FormName()
		counts[name]++
		data, err := io.ReadAll(part)
		if err != nil {
			return tokenSlot{}, false
		}
		if !bytes.Contains(data, []byte(aliasPrefix)) {
			continue
		}
		if !fieldName.MatchString(name) || part.Header.Get("Content-Transfer-Encoding") != "" ||
			part.Header.Get("Content-Encoding") != "" ||
			part.Header.Get("Content-Length") != "" ||
			len(part.Header.Values("Content-Disposition")) != 1 {
			return tokenSlot{}, false
		}
		local, ok := aliasSlot(data)
		base := bytes.Index(body, data)
		if !ok || base < 0 || bytes.LastIndex(body, data) != base {
			return tokenSlot{}, false
		}
		slot = local
		slot.part = name
		slot.start += base
		slot.end += base
	}
	return tokenSlot{}, false
}
