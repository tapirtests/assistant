package generation

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/tapirtests/core/format"
	"github.com/tapirtests/core/model"
)

type Rule struct {
	ID          string   `json:"id"`
	Description string   `json:"description"`
	RequestIDs  []string `json:"requestIds"`
	Source      string   `json:"source"`
}
type Expectation struct {
	StepID      string `json:"stepId"`
	Index       *int   `json:"expectIndex"`
	Kind        string `json:"kind"`
	RuleID      string `json:"ruleId,omitempty"`
	Description string `json:"description"`
}
type Binding struct {
	ScenarioID           string `json:"scenarioId"`
	AssertionFingerprint string `json:"assertionFingerprint"`
	Expectation
}
type ruleFile struct {
	Version  int       `json:"version"`
	Rules    []Rule    `json:"rules"`
	Bindings []Binding `json:"bindings"`
}

func (r ruleFile) index(id string) int {
	return slices.IndexFunc(r.Rules, func(v Rule) bool { return v.ID == id })
}
func readRules(raw []byte, p *model.Project) (ruleFile, error) {
	r := ruleFile{1, []Rule{}, []Binding{}}
	if raw != nil {
		r = ruleFile{}
		if e := decodeStrict(raw, &r); e != nil {
			return r, e
		}
	}
	if r.Version != 1 {
		return r, errors.New("unsupported rules version")
	}
	for i, v := range r.Rules {
		if v.ID == "" || strings.TrimSpace(v.Description) == "" || v.Source == "" || len(v.RequestIDs) == 0 || r.index(v.ID) != i {
			return r, fmt.Errorf("invalid or duplicate rule %q", v.ID)
		}
		for _, id := range v.RequestIDs {
			if p.Requests[model.RequestID(id)] == nil {
				return r, fmt.Errorf("unknown rule operation %q", id)
			}
		}
	}
	seen := map[string]bool{}
	for _, b := range r.Bindings {
		scenario := p.Scenarios[model.ScenarioID(b.ScenarioID)]
		if scenario == nil {
			return r, fmt.Errorf("unknown bound scenario %q", b.ScenarioID)
		}
		if b.Index == nil {
			return r, errors.New("missing expectIndex")
		}
		k := fmt.Sprintf("%q/%q/%d", b.ScenarioID, b.StepID, *b.Index)
		if seen[k] {
			return r, fmt.Errorf("duplicate binding %s", k)
		}
		seen[k] = true
		fingerprint, err := assertionFingerprint(scenario, b.Expectation)
		if err != nil || strings.TrimSpace(b.Description) == "" {
			return r, fmt.Errorf("invalid assertion reference %s", k)
		}
		if b.AssertionFingerprint != fingerprint {
			return r, fmt.Errorf("assertion no longer matches its saved binding %s", k)
		}
		switch b.Kind {
		case "contract", "hypothesis":
			if b.RuleID != "" {
				return r, errors.New("unexpected ruleId")
			}
		case "rule":
			if r.index(b.RuleID) < 0 {
				return r, fmt.Errorf("unknown rule %q", b.RuleID)
			}
		default:
			return r, fmt.Errorf("unknown evidence kind %q", b.Kind)
		}
	}
	return r, nil
}

func assertionFingerprint(scenario *model.ScenarioDef, binding Expectation) (string, error) {
	if binding.Index == nil || *binding.Index < 0 {
		return "", errors.New("invalid or missing expectIndex")
	}
	for _, step := range scenario.Steps {
		call := step.(*model.RequestCall)
		if call.ID != binding.StepID || *binding.Index >= len(call.Expect) {
			continue
		}
		data, err := json.Marshal(struct {
			RequestID model.RequestID
			Assertion model.Assertion
		}{call.RequestID, call.Expect[*binding.Index]})
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("sha256:%x", sha256.Sum256(data)), nil
	}
	return "", fmt.Errorf("unknown assertion %q at index %d", binding.StepID, *binding.Index)
}

func ruleResult(base Pair, p *model.Project, r ruleFile, v reply, out Result) (Result, error) {
	if v.RuleChange == nil {
		for _, c := range v.Cases {
			switch c.Action {
			case "show":
				i := r.index(c.RuleID)
				if i < 0 {
					return out, errors.New("unknown rule")
				}
				c.Rule = &r.Rules[i]
			case "clarify":
				if c.Question == "" {
					return out, errors.New("missing question")
				}
			default:
				return out, errors.New("expected show or clarify")
			}
			out.Cases = append(out.Cases, c.Case)
		}
		if len(out.Cases) == 0 && len(r.Rules) > 0 {
			return out, errors.New("choose a rule to display")
		}
		return out, nil
	}
	if len(v.Cases) > 0 {
		return out, errors.New("ruleChange must be separate from cases")
	}
	change := v.RuleChange
	i := r.index(change.Rule.ID)
	switch {
	case change.Action == "add" && i < 0:
		r.Rules = append(r.Rules, change.Rule)
	case change.Action == "update" && i >= 0:
		r.Rules[i] = change.Rule
	default:
		return out, errors.New("rule action and existing rule id disagree")
	}
	for _, b := range r.Bindings {
		if b.RuleID == change.Rule.ID && !slices.Contains(out.RelatedScenarioIDs, b.ScenarioID) {
			out.RelatedScenarioIDs = append(out.RelatedScenarioIDs, b.ScenarioID)
		}
	}
	candidate := base
	var err error
	candidate.Rules, err = marshalWithLayout(base.Rules, r)
	if err != nil {
		return out, err
	}
	if _, err := readRules(candidate.Rules, p); err != nil {
		return out, err
	}
	out.Cases = []Case{{Case: change.Rule.Description, Action: change.Action, Rule: &change.Rule, RuleID: change.Rule.ID}}
	out.Candidate = &candidate
	return out, nil
}

func groupJSON(doc map[string]any, path string) (map[string]any, error) {
	g, _ := doc["root"].(map[string]any)
	for _, part := range strings.Split(strings.TrimPrefix(path, "/root"), "/") {
		if part == "" {
			continue
		}
		main, _ := g["main"].(map[string]any)
		groups, _ := main["groups"].([]any)
		g = nil
		for _, item := range groups {
			child, _ := item.(map[string]any)
			if child["name"] == part {
				g = child
				break
			}
		}
	}
	if g == nil {
		return nil, errors.New("selected group is missing")
	}
	return g, nil
}
func obj(raw []byte) (map[string]any, error) {
	var m map[string]any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	err := d.Decode(&m)
	if err == nil && m == nil {
		err = errors.New("expected a JSON object")
	}
	return m, err
}

func build(base Pair, p *model.Project, g *model.Group, path string, r ruleFile, v reply, selected string) (Result, error) {
	out := Result{Mode: v.Mode, RequestID: v.RequestID, Group: path, Cases: []Case{}}
	if v.Mode == "rules" {
		return ruleResult(base, p, r, v, out)
	}
	if v.RuleChange != nil || v.Mode != "suite" && v.Mode != "single" || len(v.Cases) == 0 || len(v.Cases) > 24 || v.Mode == "single" && len(v.Cases) != 1 {
		return out, errors.New("invalid mode or number of cases")
	}
	if selected != "" && selected != v.RequestID {
		return out, fmt.Errorf("use selected requestId %q", selected)
	}
	if v.RequestID != "" && p.Requests[model.RequestID(v.RequestID)] == nil {
		return out, errors.New("unknown target requestId")
	}
	doc, err := obj(base.Project)
	if err != nil {
		return out, err
	}
	group, err := groupJSON(doc, path)
	if err != nil {
		return out, err
	}
	main, _ := group["main"].(map[string]any)
	if main == nil {
		main = map[string]any{}
		group["main"] = main
	}
	scenarios, _ := doc["scenarios"].(map[string]any)
	if scenarios == nil {
		scenarios = map[string]any{}
		doc["scenarios"] = scenarios
	}
	added := map[string]bool{}
	for _, c := range v.Cases {
		if strings.TrimSpace(c.Case.Case) == "" {
			return out, errors.New("each case needs a purpose")
		}
		switch c.Action {
		case "clarify":
			if strings.TrimSpace(c.Question) == "" {
				return out, errors.New("clarify requires a question")
			}
		case "reuse":
			if err := verifyReuse(g, p, c, v.RequestID); err != nil {
				return out, err
			}
		case "add":
			if c.ScenarioID == "" || v.RequestID == "" || len(c.Expectations) == 0 {
				return out, errors.New("add requires scenarioId, target and assertion sources")
			}
			def, err := obj(c.Scenario)
			if err != nil {
				return out, err
			}
			def["generatedBy"] = "llm"
			call := map[string]any{"scenarioId": c.ScenarioID}
			if len(c.Call) > 0 {
				call, err = obj(c.Call)
				if err != nil || call["scenarioId"] != c.ScenarioID {
					return out, errors.New("invalid group call")
				}
			}
			if bytes.Contains(c.Scenario, []byte(hidden)) || bytes.Contains(c.Call, []byte(hidden)) {
				return out, errors.New("use a variable reference instead of redacted literals")
			}
			if id := equivalent(main, scenarios, def, call, g, p, v.RequestID); id != "" {
				c.Action = "reuse"
				c.ScenarioID = id
				c.Expectations = nil
				break
			}
			if _, exists := scenarios[c.ScenarioID]; exists {
				return out, fmt.Errorf("scenarioId %q already exists", c.ScenarioID)
			}
			added[c.ScenarioID] = true
			scenarios[c.ScenarioID] = def
			calls, _ := main["scenarios"].([]any)
			main["scenarios"] = append(calls, call)
			for i, e := range c.Expectations {
				if e.Kind == "rule" && e.RuleID == "" {
					cited := citedRule(e.Description, r)
					if cited == "" {
						return out, fmt.Errorf("expectations[%d] of %s is missing ruleId: set the ruleId field to the exact confirmed rule ID from rules.rules, separately from description", i, c.ScenarioID)
					}
					e.RuleID = cited
					c.Expectations[i] = e
				}
				r.Bindings = append(r.Bindings, Binding{ScenarioID: c.ScenarioID, Expectation: e})
			}
		default:
			return out, fmt.Errorf("unknown action %q", c.Action)
		}
		out.Cases = append(out.Cases, c.Case)
	}
	if len(added) == 0 {
		return out, nil
	}
	candidate := Pair{}
	candidate.Project, err = marshalWithLayout(base.Project, doc)
	if err != nil {
		return out, err
	}
	checked, diags := format.Decode(candidate.Project, "tapir.json")
	if diags.HasErrors() {
		return out, diagnosticError(diags)
	}
	for i := range r.Bindings {
		binding := &r.Bindings[i]
		if !added[binding.ScenarioID] {
			continue
		}
		binding.AssertionFingerprint, err = assertionFingerprint(checked.Scenarios[model.ScenarioID(binding.ScenarioID)], binding.Expectation)
		if err != nil {
			return out, err
		}
	}
	candidate.Rules, err = marshalWithLayout(base.Rules, r)
	if err != nil {
		return out, err
	}
	if _, err = readRules(candidate.Rules, checked); err != nil {
		return out, err
	}
	for id := range added {
		if err = checkEvidence(checked.Scenarios[model.ScenarioID(id)], r, v.RequestID); err != nil {
			return out, err
		}
	}
	out.Candidate = &candidate
	return out, nil
}
func checkEvidence(s *model.ScenarioDef, r ruleFile, target string) error {
	hit := false
	assertions := 0
	bindings := 0
	for _, b := range r.Bindings {
		if b.ScenarioID == s.ID.String() {
			bindings++
		}
	}
	for _, step := range s.Steps {
		c := step.(*model.RequestCall)
		if c.IgnoreError {
			return errors.New("generated scenarios must fail on errors")
		}
		assertions += len(c.Expect)
		if c.RequestID.String() == target && len(c.Expect) > 0 {
			hit = true
		}
		for _, b := range r.Bindings {
			if b.ScenarioID == s.ID.String() && b.StepID == c.ID && b.Kind == "rule" {
				rule := r.Rules[r.index(b.RuleID)]
				if !slices.Contains(rule.RequestIDs, target) && !slices.Contains(rule.RequestIDs, c.RequestID.String()) {
					return errors.New("rule scope does not include step or target")
				}
			}
		}
	}
	if !hit || assertions != bindings {
		return errors.New("each assertion needs an evidence binding and the target needs an assertion")
	}
	return nil
}

// Compare executable behavior, ignoring display metadata, step IDs and assertion ordering.
func behavior(def map[string]any) any {
	clean := map[string]any{}
	for _, k := range []string{"inputs", "outputs"} {
		if def[k] != nil {
			clean[k] = def[k]
		}
	}
	var steps []any
	raw, _ := def["steps"].([]any)
	for _, v := range raw {
		step, _ := v.(map[string]any)
		c := map[string]any{}
		for k, x := range step {
			if k == "id" || k == "description" {
				continue
			}
			if k == "expect" {
				arr, _ := x.([]any)
				ordered := []string{}
				for _, a := range arr {
					b, _ := json.Marshal(a)
					ordered = append(ordered, string(b))
				}
				sort.Strings(ordered)
				c[k] = ordered
			} else {
				c[k] = x
			}
		}
		steps = append(steps, c)
	}
	clean["steps"] = steps
	return clean
}
func equivalent(main, defs, def, call map[string]any, group *model.Group, project *model.Project, target string) string {
	calls, _ := main["scenarios"].([]any)
	for _, v := range calls {
		other, _ := v.(map[string]any)
		id, _ := other["scenarioId"].(string)
		existing, _ := defs[id].(map[string]any)
		if hasTarget(group, project, id, target) && reflect.DeepEqual(call["inputs"], other["inputs"]) && reflect.DeepEqual(call["outputs"], other["outputs"]) && reflect.DeepEqual(behavior(existing), behavior(def)) {
			return id
		}
	}
	return ""
}

// Recover an explicit, unique citation when the model put the rule ID in its
// explanation instead of the structured field. Never infer a source by scope.
func citedRule(description string, rules ruleFile) string {
	var found string
	for _, rule := range rules.Rules {
		token := regexp.MustCompile("(^|[^[:alnum:]_-])" + regexp.QuoteMeta(rule.ID) + "($|[^[:alnum:]_-])")
		if token.MatchString(description) {
			if found != "" {
				return ""
			}
			found = rule.ID
		}
	}
	return found
}
