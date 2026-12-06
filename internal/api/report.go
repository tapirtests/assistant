package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/tapirtests/core/model"
	"github.com/tapirtests/core/report"
)

const masked = "[REDACTED]"

var (
	credentialName     = regexp.MustCompile(`(?i)(authorization|password|passwd|secret|token|api[-_.]?key|cookie|credential|private[-_]?key)`)
	routeField         = regexp.MustCompile(`\{([^{}]+)\}`)
	fieldWord          = regexp.MustCompile(`[a-zA-Z0-9_-]+`)
	credentialPair     = regexp.MustCompile(`(?i)(["']?([a-z0-9_.-]+)["']?\s*[:=]\s*)(?:"([^"]*)"|'([^']*)'|([^&\s,;\]}]+))`)
	authorizationValue = regexp.MustCompile(`(?i)\b(Basic|Bearer)\s+([a-z0-9._~+/-]+=*)`)
	queryCredential    = regexp.MustCompile(`([?&])([^?&=#\s]+)=([^&\s#"'<>]*)`)
	urlCredential      = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)([^/@\s<>"]+)@`)
)

type reportMask struct {
	names          map[string]bool
	values         map[string]bool
	boundaryValues []string
	textReplacer   *strings.Replacer
	project        *model.Project
	routes         map[string]*regexp.Regexp
}

func newReportMask(p *model.Project, env map[string]string) *reportMask {
	m := &reportMask{names: map[string]bool{}, values: map[string]bool{}, project: p, routes: map[string]*regexp.Regexp{}}
	for _, declaration := range p.Env {
		if declaration.Secret {
			m.names[strings.ToLower(declaration.Name)] = true
			m.remember(env[declaration.Name])
		}
	}
	for _, scheme := range p.SecuritySchemes {
		if scheme != nil {
			m.names[strings.ToLower(scheme.ParamName)] = true
		}
	}
	for _, request := range p.Requests {
		for _, input := range request.Inputs {
			_, field, ok := strings.Cut(input.Name, ".")
			if !ok {
				field = input.Name
			}
			m.schema(input.Schema, field)
		}
		for _, response := range request.Responses {
			m.schema(response.Schema, "")
		}
	}
	for id, request := range p.Requests {
		if operation, ok := request.Operation.(model.HTTPOperation); ok {
			m.routes[id.String()] = m.route(operation.Path)
		}
	}
	return m
}

func (m *reportMask) route(path string) *regexp.Regexp {
	var pattern strings.Builder
	end := 0
	private := false
	for _, span := range routeField.FindAllStringSubmatchIndex(path, -1) {
		pattern.WriteString(regexp.QuoteMeta(path[end:span[0]]))
		if m.sensitive(path[span[2]:span[3]]) {
			pattern.WriteString(`([^/?#"'<>\s]+)`)
			private = true
		} else {
			pattern.WriteString(`[^/?#"'<>\s]+`)
		}
		end = span[1]
	}
	if !private {
		return nil
	}
	pattern.WriteString(regexp.QuoteMeta(path[end:]))
	pattern.WriteString(`(?:[?#"'<>\s]|$)`)
	matcher, _ := regexp.Compile(pattern.String())
	return matcher
}

func (m *reportMask) requestText(value, requestID string, collect bool) string {
	if route := m.routes[requestID]; route != nil {
		value = route.ReplaceAllStringFunc(value, func(match string) string {
			spans := route.FindStringSubmatchIndex(match)
			var clean strings.Builder
			end := 0
			for i := 2; i < len(spans); i += 2 {
				if collect {
					literal := match[spans[i]:spans[i+1]]
					m.remember(literal)
					if decoded, err := url.PathUnescape(literal); err == nil {
						m.remember(decoded)
					}
				}
				clean.WriteString(match[end:spans[i]])
				clean.WriteString(masked)
				end = spans[i+1]
			}
			clean.WriteString(match[end:])
			return clean.String()
		})
	}
	return m.text(value, collect)
}

func (m *reportMask) schema(raw model.Schema, name string) {
	var schema map[string]any
	if json.Unmarshal(raw, &schema) == nil {
		m.schemaFields(schema, name)
	}
}

func (m *reportMask) schemaFields(schema map[string]any, name string) {
	writeOnly, _ := schema["writeOnly"].(bool)
	secret, _ := schema["x-secret"].(bool)
	format, _ := schema["format"].(string)
	if name != "" && (writeOnly || secret || strings.EqualFold(format, "password")) {
		m.names[strings.ToLower(name)] = true
	}
	if m.sensitive(name) {
		for _, key := range []string{"example", "examples", "default", "enum", "const"} {
			m.walk(schema[key], true, true)
		}
	}
	properties, _ := schema["properties"].(map[string]any)
	for key, child := range properties {
		if child, ok := child.(map[string]any); ok {
			m.schemaFields(child, key)
		}
	}
	if items, ok := schema["items"].(map[string]any); ok {
		m.schemaFields(items, name)
	}
	for _, key := range []string{"allOf", "anyOf", "oneOf"} {
		variants, _ := schema[key].([]any)
		for _, variant := range variants {
			if child, ok := variant.(map[string]any); ok {
				m.schemaFields(child, name)
			}
		}
	}
}

func (m *reportMask) sensitive(name string) bool {
	lower := strings.ToLower(name)
	if m.names[lower] || strings.HasPrefix(lower, "auth.") || credentialName.MatchString(name) {
		return true
	}
	for _, part := range fieldWord.FindAllString(name, -1) {
		if m.names[strings.ToLower(part)] {
			return true
		}
	}
	return false
}

func (m *reportMask) remember(s string) {
	if s == "" || s == masked {
		return
	}
	for _, variant := range []string{s, url.QueryEscape(s), url.PathEscape(s)} {
		m.values[variant] = true
	}
}

func (m *reportMask) knownTextValues() {
	values := make([]string, 0, len(m.values))
	for value := range m.values {
		values = append(values, value)
	}
	slices.SortFunc(values, func(a, b string) int {
		if len(a) != len(b) {
			return len(b) - len(a)
		}
		return strings.Compare(a, b)
	})
	var pairs []string
	for _, value := range values {
		if len(value) < 4 || numeric(value) {
			m.boundaryValues = append(m.boundaryValues, value)
		} else {
			pairs = append(pairs, value, masked)
		}
	}
	m.textReplacer = strings.NewReplacer(pairs...)
}

func (m *reportMask) text(value string, collect bool) string {
	value = urlCredential.ReplaceAllStringFunc(value, func(match string) string {
		fields := urlCredential.FindStringSubmatch(match)
		if collect {
			for _, part := range strings.SplitN(fields[2], ":", 2) {
				m.remember(part)
				if decoded, err := url.PathUnescape(part); err == nil {
					m.remember(decoded)
				}
			}
		}
		return fields[1] + masked + "@"
	})
	value = authorizationValue.ReplaceAllStringFunc(value, func(match string) string {
		fields := authorizationValue.FindStringSubmatch(match)
		if collect {
			m.remember(fields[2])
		}
		return fields[1] + " " + masked
	})
	value = queryCredential.ReplaceAllStringFunc(value, func(match string) string {
		fields := queryCredential.FindStringSubmatch(match)
		name, _ := url.QueryUnescape(fields[2])
		if !m.sensitive(name) {
			return match
		}
		if collect {
			m.remember(fields[3])
			if decoded, err := url.QueryUnescape(fields[3]); err == nil {
				m.remember(decoded)
			}
		}
		return fields[1] + fields[2] + "=" + masked
	})
	value = credentialPair.ReplaceAllStringFunc(value, func(match string) string {
		fields := credentialPair.FindStringSubmatch(match)
		if !m.sensitive(fields[2]) {
			return match
		}
		if collect {
			for _, part := range fields[3:] {
				m.remember(part)
				if decoded, err := url.QueryUnescape(part); err == nil {
					m.remember(decoded)
				}
			}
		}
		return fields[1] + masked
	})
	if collect {
		return value
	}
	if m.values[value] {
		return masked
	}
	value = m.textReplacer.Replace(value)
	for _, literal := range m.boundaryValues {
		if strings.Contains(value, literal) {
			value = replaceWord(value, literal)
		}
	}
	return value
}

func numeric(value string) bool {
	var n json.Number
	return value != "" && json.Unmarshal([]byte(value), &n) == nil
}

func replaceWord(text, literal string) string {
	parts := strings.Split(text, literal)
	if len(parts) == 1 {
		return text
	}
	var out strings.Builder
	out.WriteString(parts[0])
	offset := len(parts[0])
	for _, part := range parts[1:] {
		end := offset + len(literal)
		if (offset == 0 || !wordByte(text[offset-1])) && (end == len(text) || !wordByte(text[end])) {
			out.WriteString(masked)
		} else {
			out.WriteString(literal)
		}
		out.WriteString(part)
		offset = end + len(part)
	}
	return out.String()
}

func wordByte(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c == '_'
}

func (m *reportMask) scalar(value string, private, collect bool) string {
	if private {
		if collect {
			m.remember(value)
			m.text(value, true)
		}
		return masked
	}
	return m.text(value, collect)
}

func (m *reportMask) walk(value any, private, collect bool) any {
	switch v := value.(type) {
	case string:
		return m.scalar(v, private, collect)
	case json.Number:
		return m.number(v, string(v), private, collect)
	case float64:
		number, _ := json.Marshal(v)
		return m.number(v, string(number), private, collect)
	case []any:
		for i, child := range v {
			clean := m.walk(child, private, collect)
			if !collect {
				v[i] = clean
			}
		}
	case map[string]any:
		if collect {
			for key, child := range v {
				m.walk(child, private || m.sensitive(key), true)
			}
			return value
		}
		out := make(map[string]any, len(v))
		for key, child := range v {
			out[m.text(key, false)] = m.walk(child, private || m.sensitive(key), false)
		}
		return out
	default:
		if private && value != nil {
			return masked
		}
	}
	return value
}

func (m *reportMask) number(value any, number string, private, collect bool) any {
	if private && collect {
		m.remember(number)
	}
	if private || !collect && m.values[number] {
		return masked
	}
	return value
}

func (m *reportMask) payload(value any, private, collect bool) any {
	switch value.(type) {
	case nil, string, json.Number, float64, []any, map[string]any:
		return m.walk(value, private, collect)
	}
	data, err := json.Marshal(value)
	if err != nil {
		return masked
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	var decoded any
	if err := d.Decode(&decoded); err != nil {
		return masked
	}
	return m.walk(decoded, private, collect)
}

func (m *reportMask) headers(headers map[string]string, collect bool) {
	for name, value := range headers {
		clean := m.scalar(value, m.sensitive(name), collect)
		if !collect {
			headers[name] = clean
		}
	}
}

func (m *reportMask) step(step *report.Step, extracted map[string]string, collect bool) {
	message := m.requestText(step.Error, step.RequestID, collect)
	if !collect {
		step.Error = message
	}
	if req := step.Request; req != nil {
		m.headers(req.Headers, collect)
		line := m.requestText(req.Line, step.RequestID, collect)
		body := m.payload(req.Body, false, collect)
		if !collect {
			req.Line, req.Body = line, body
		}
	}
	if res := step.Response; res != nil {
		m.headers(res.Headers, collect)
		body := m.payload(res.Body, false, collect)
		if !collect {
			res.Body = body
		}
	}
	for name, value := range step.Extracted {
		clean := m.payload(value, m.sensitive(name) || m.sensitive(extracted[name]), collect)
		if !collect {
			step.Extracted[name] = clean
		}
	}
	for i := range step.Assertions {
		assertion := &step.Assertions[i]
		private := m.sensitive(assertion.Path)
		expected := m.payload(assertion.Expected, private, collect)
		actual := m.payload(assertion.Actual, private, collect)
		message := m.scalar(assertion.Message, private && assertion.Message != "", collect)
		if !collect {
			assertion.Expected, assertion.Actual, assertion.Message = expected, actual, message
		}
	}
}

func (m *reportMask) scenario(s *report.Scenario, collect bool) {
	if s == nil {
		return
	}
	message := m.text(s.Error, collect)
	if !collect {
		s.Error = message
	}
	extractions := map[string]map[string]string{}
	if definition := m.project.Scenarios[model.ScenarioID(s.ScenarioID)]; definition != nil {
		for _, item := range definition.Steps {
			if call, ok := item.(*model.RequestCall); ok {
				extractions[call.ID] = call.Extract
			}
		}
	}
	for _, step := range s.Steps {
		m.step(step, extractions[step.ID], collect)
	}
}

func (m *reportMask) group(g *report.Group, collect bool) {
	if g == nil {
		return
	}
	message := m.text(g.Error, collect)
	if !collect {
		g.Error = message
	}
	for _, scenarios := range [][]*report.Scenario{g.Setup, g.Main, g.TearDown} {
		for _, s := range scenarios {
			m.scenario(s, collect)
		}
	}
	for _, child := range g.Groups {
		m.group(child, collect)
	}
}

func publicReport(run *report.Run, err error, project *model.Project, env map[string]string) (*report.Run, error) {
	m := newReportMask(project, env)
	if run != nil {
		m.text(run.Error, true)
		m.group(run.Root, true)
		m.scenario(run.Scenario, true)
	}
	if err != nil {
		m.text(err.Error(), true)
	}
	m.knownTextValues()
	if run != nil {
		run.Error = m.text(run.Error, false)
		m.group(run.Root, false)
		m.scenario(run.Scenario, false)
	}
	if err != nil {
		err = errors.New(m.text(err.Error(), false))
	}
	return run, err
}
