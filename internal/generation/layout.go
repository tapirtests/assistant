package generation

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
)

type jsonEntry struct {
	key   string
	start int
	value json.RawMessage
	end   int
}

func marshalWithLayout(original []byte, value any) ([]byte, error) {
	candidate, err := marshal(value)
	if err != nil {
		return nil, err
	}
	return preserveLayout(original, candidate)
}

// preserveLayout uses the original ordering and whitespace wherever the
// candidate keeps an existing value. New object members follow existing ones.
func preserveLayout(original, candidate []byte) ([]byte, error) {
	if original == nil || candidate == nil {
		return candidate, nil
	}
	if !json.Valid(original) || !json.Valid(candidate) {
		return nil, errors.New("cannot preserve layout of invalid JSON")
	}
	old := bytes.TrimSpace(original)
	next := bytes.TrimSpace(candidate)
	var result bytes.Buffer
	start := bytes.Index(original, old)
	result.Write(original[:start])
	if err := mergeJSONLayout(&result, old, next, lineIndent(original[:start]), "  "); err != nil {
		return nil, err
	}
	result.Write(original[start+len(old):])
	return result.Bytes(), nil
}

func mergeJSONLayout(out *bytes.Buffer, original, candidate []byte, indent, unit string) error {
	if bytes.Equal(original, candidate) || equalJSONStrings(original, candidate) {
		out.Write(original)
		return nil
	}
	if original[0] != candidate[0] || original[0] != '{' && original[0] != '[' {
		return writeJSONValue(out, candidate, indent, unit, false)
	}

	oldEntries, err := jsonEntries(original)
	if err != nil {
		return err
	}
	newEntries, err := jsonEntries(candidate)
	if err != nil {
		return err
	}
	object := original[0] == '{'
	newByKey := make(map[string]jsonEntry)
	if object {
		for _, entry := range newEntries {
			newByKey[entry.key] = entry
		}
	}
	originalKeys := make(map[string]bool)
	canMerge := len(newEntries) >= len(oldEntries)
	for _, entry := range oldEntries {
		originalKeys[entry.key] = true
		if object {
			_, exists := newByKey[entry.key]
			canMerge = canMerge && exists
		}
	}
	childIndent, childUnit, multiline, separator := childLayout(original, oldEntries, indent, unit)
	if !canMerge {
		return writeJSONValue(out, candidate, indent, childUnit, !multiline)
	}

	cursor := 0
	for index, oldEntry := range oldEntries {
		newEntry := newEntries[index]
		if object {
			newEntry = newByKey[oldEntry.key]
		}
		valueStart := oldEntry.end - len(oldEntry.value)
		out.Write(original[cursor:valueStart])
		if err := mergeJSONLayout(out, oldEntry.value, newEntry.value, childIndent, childUnit); err != nil {
			return err
		}
		cursor = oldEntry.end
	}
	additions := newEntries[len(oldEntries):]
	if object {
		additions = newEntries
	}
	if len(oldEntries) == 0 {
		out.WriteByte(original[0])
		cursor = 1
	}
	wroteEntry := len(oldEntries) > 0
	for _, entry := range additions {
		if object && originalKeys[entry.key] {
			continue
		}
		if wroteEntry {
			out.WriteByte(',')
		}
		out.WriteString(separator)
		if object {
			key, err := json.Marshal(entry.key)
			if err != nil {
				return err
			}
			out.Write(key)
			out.WriteByte(':')
			if multiline {
				out.WriteByte(' ')
			}
		}
		if err := writeJSONValue(out, entry.value, childIndent, childUnit, !multiline); err != nil {
			return err
		}
		wroteEntry = true
	}
	out.Write(original[cursor:])
	return nil
}

func jsonEntries(raw []byte) ([]jsonEntry, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if _, err := decoder.Token(); err != nil {
		return nil, err
	}
	var entries []jsonEntry
	for decoder.More() {
		entry := jsonEntry{start: int(decoder.InputOffset())}
		for slices.Contains([]byte{' ', '\r', '\n', '\t', ','}, raw[entry.start]) {
			entry.start++
		}
		if raw[0] == '{' {
			token, err := decoder.Token()
			if err != nil {
				return nil, err
			}
			entry.key = token.(string)
		}
		if err := decoder.Decode(&entry.value); err != nil {
			return nil, err
		}
		entry.end = int(decoder.InputOffset())
		entries = append(entries, entry)
	}
	return entries, nil
}

func childLayout(raw []byte, entries []jsonEntry, indent, unit string) (string, string, bool, string) {
	if len(entries) == 0 {
		if bytes.ContainsRune(raw, '\n') {
			return indent + unit, unit, true, "\n" + indent + unit
		}
		return indent, unit, false, ""
	}
	leadingSpace := raw[1:entries[0].start]
	if bytes.ContainsRune(leadingSpace, '\n') {
		child := lineIndent(leadingSpace)
		if len(child) > len(indent) && child[:len(indent)] == indent {
			unit = child[len(indent):]
		}
		newline := "\n"
		if bytes.Contains(leadingSpace, []byte("\r\n")) {
			newline = "\r\n"
		}
		return child, unit, true, newline + child
	}
	if len(entries) > 1 {
		between := raw[entries[0].end:entries[1].start]
		comma := bytes.IndexByte(between, ',')
		return indent, unit, false, string(between[comma+1:])
	}
	return indent, unit, false, string(leadingSpace)
}

func lineIndent(prefix []byte) string {
	line := prefix[bytes.LastIndexByte(prefix, '\n')+1:]
	return string(line[:len(line)-len(bytes.TrimLeft(line, " \t"))])
}

func equalJSONStrings(first, second []byte) bool {
	if first[0] != '"' || second[0] != '"' {
		return false
	}
	var left, right string
	return json.Unmarshal(first, &left) == nil && json.Unmarshal(second, &right) == nil && left == right
}

func writeJSONValue(out *bytes.Buffer, value []byte, indent, unit string, compact bool) error {
	if compact {
		return json.Compact(out, value)
	}
	return json.Indent(out, value, indent, unit)
}
