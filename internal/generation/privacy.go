package generation

import (
	"bytes"
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	"github.com/tapirtests/core/model"
)

const hidden = "[REDACTED]"

var (
	sensitive   = regexp.MustCompile(`(?i)(authorization|password|passwd|secret|token|api[-_.]?key|cookie|credential|private[-_]?key)`)
	authValue   = regexp.MustCompile(`(?i)\b(Bearer|Basic)\s+([a-z0-9._~+/=-]+)`)
	urlUserInfo = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)([^/@\s<>"']+@)`)
	assignment  = regexp.MustCompile(`(?i)(\b(?:password|passwd|secret|[a-z0-9_-]*token|api[-_. ]?key|credential|private[-_ ]?key|cookie)\s*[:=]\s*["']?)([^\s&;,"'<>{}\[\]]+)`)
	envRef      = regexp.MustCompile(`\{\{env\.[A-Za-z_][A-Za-z0-9_]*\}\}`)
)

type masker struct {
	secrets  []string
	names    map[string]bool
	literals *strings.Replacer
}

func (m masker) redact(s string) string {
	s = urlUserInfo.ReplaceAllStringFunc(s, func(match string) string {
		scheme, userInfo, _ := strings.Cut(match, "://")
		user, password, hasPassword := strings.Cut(strings.TrimSuffix(userInfo, "@"), ":")
		if hasPassword {
			return scheme + "://" + hideCredential(user) + ":" + hideCredential(password) + "@"
		}
		return scheme + "://" + hideCredential(user) + "@"
	})
	var result strings.Builder
	end := 0
	for _, span := range envRef.FindAllStringIndex(s, -1) {
		result.WriteString(m.redactLiteral(s[end:span[0]]))
		result.WriteString(s[span[0]:span[1]])
		end = span[1]
	}
	result.WriteString(m.redactLiteral(s[end:]))
	return result.String()
}

func hideCredential(value string) string {
	if envRef.FindString(value) == value {
		return value
	}
	return hidden
}

func (m masker) redactLiteral(s string) string {
	if m.literals != nil {
		s = m.literals.Replace(s)
	}
	s = authValue.ReplaceAllString(s, "${1} "+hidden)
	return assignment.ReplaceAllString(s, "${1}"+hidden)
}

func (m masker) redactJSON(data []byte) []byte {
	var value any
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if decoder.Decode(&value) != nil {
		return []byte("null")
	}
	clean, _ := json.Marshal(m.walk(value, false, false, false))
	return clean
}

func (m masker) isSensitive(name string) bool {
	return strings.HasPrefix(strings.ToLower(name), "auth.") || sensitive.MatchString(name) || m.names[strings.ToLower(name)]
}

// A private schema retains its structure and types while dropping literal
// examples and constraints that may encode the credential itself.
func (m *masker) walk(value any, private, schema, collect bool) any {
	switch value := value.(type) {
	case string:
		if private && !schema && value != "" && envRef.FindString(value) != value {
			if collect {
				m.secrets = append(m.secrets, value)
			}
			return hidden
		}
		if collect {
			for _, literal := range authValue.FindAllStringSubmatch(value, -1) {
				m.secrets = append(m.secrets, literal[2])
			}
			for _, literal := range assignment.FindAllStringSubmatch(value, -1) {
				m.secrets = append(m.secrets, literal[2])
			}
			for _, match := range urlUserInfo.FindAllStringSubmatch(value, -1) {
				_, password, hasPassword := strings.Cut(strings.TrimSuffix(match[2], "@"), ":")
				if hasPassword && hideCredential(password) == hidden {
					m.secrets = append(m.secrets, password)
				}
			}
		}
		return m.redact(value)
	case json.Number:
		if private && !schema {
			if collect {
				m.secrets = append(m.secrets, string(value))
			}
			return hidden
		}
	case []any:
		for i, child := range value {
			replacement := m.walk(child, private, schema, collect)
			if !collect {
				value[i] = replacement
			}
		}
	case map[string]any:
		name, _ := value["name"].(string)
		path, _ := value["path"].(string)
		declared, _ := value["secret"].(bool)
		namedSecret := declared || m.isSensitive(name) || m.isSensitive(path)
		for key, child := range value {
			childSchema := schema || key == "schema"
			childPrivate := private || m.isSensitive(key)
			switch key {
			case "default", "example", "examples", "value", "enum", "const":
				childPrivate = childPrivate || namedSecret
				childSchema = false
			case "schema":
				childPrivate = childPrivate || namedSecret
			case "name", "secret":
				childPrivate = private
			}
			replacement := m.walk(child, childPrivate, childSchema, collect)
			if !collect {
				value[key] = replacement
			}
		}
	}
	return value
}

func maskProject(raw []byte, project *model.Project) (masker, []byte, error) {
	var view map[string]any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&view); err != nil {
		return masker{}, nil, err
	}
	m := masker{names: make(map[string]bool)}
	for _, decl := range project.Env {
		if decl.Secret {
			m.names[strings.ToLower(decl.Name)] = true
		}
	}
	for _, scheme := range project.SecuritySchemes {
		if scheme != nil {
			m.names[strings.ToLower(string(scheme.In)+"."+scheme.ParamName)] = true
			m.names[strings.ToLower(scheme.ParamName)] = true
		}
	}
	m.walk(view, false, false, true)
	delete(view, "baseUrl")
	delete(view, "spec")
	slices.SortFunc(m.secrets, func(a, b string) int {
		if delta := len(b) - len(a); delta != 0 {
			return delta
		}
		return strings.Compare(a, b)
	})
	m.secrets = slices.Compact(m.secrets)
	pairs := make([]string, 0, len(m.secrets)*2)
	for _, secret := range m.secrets {
		pairs = append(pairs, secret, hidden)
	}
	m.literals = strings.NewReplacer(pairs...)
	clean, err := json.Marshal(m.walk(view, false, false, false))
	return m, clean, err
}
