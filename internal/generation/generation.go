package generation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"

	"github.com/tapirtests/core/diag"
	"github.com/tapirtests/core/format"
	"github.com/tapirtests/core/model"
)

const InstructionVersion = "tapir-generation-v3"
const MaxAttempts = 3

type Pair struct {
	Project, Rules []byte
}

type Input struct {
	LoadSwagger func() ([]byte, error) `json:"-"`
	Message     string                 `json:"message"`
	RequestID   string                 `json:"requestId,omitempty"`
	Group       string                 `json:"group,omitempty"`
	History     []string               `json:"-"`
	Swagger     []byte                 `json:"-"`
}

var ErrProvider = errors.New("model unavailable")

type Adapter interface {
	Complete(context.Context, []byte) ([]byte, error)
}

type Result struct {
	Mode               string   `json:"mode"`
	RequestID          string   `json:"requestId,omitempty"`
	Group              string   `json:"group"`
	Cases              []Case   `json:"cases"`
	RelatedScenarioIDs []string `json:"relatedScenarioIds,omitempty"`
	Diagnostics        []string `json:"diagnostics,omitempty"`
	Candidate          *Pair    `json:"-"`
}

type Case struct {
	Case         string        `json:"case"`
	Action       string        `json:"action"`
	ScenarioID   string        `json:"scenarioId,omitempty"`
	RuleID       string        `json:"ruleId,omitempty"`
	Question     string        `json:"question,omitempty"`
	Expectations []Expectation `json:"expectations,omitempty"`
	Rule         *Rule         `json:"rule,omitempty"`
}

type proposalCase struct {
	Case
	Scenario   json.RawMessage `json:"scenario,omitempty"`
	Call       json.RawMessage `json:"call,omitempty"`
	ReuseProof *reuseProof     `json:"reuseProof,omitempty"`
}

type reply struct {
	Mode       string         `json:"mode"`
	RequestID  string         `json:"requestId"`
	Cases      []proposalCase `json:"cases"`
	RuleChange *ruleChange    `json:"ruleChange"`
}

type ruleChange struct {
	Action string `json:"action"`
	Rule   Rule   `json:"rule"`
}

type document map[string]json.RawMessage

type prompt struct {
	Instructions       string          `json:"instructions"`
	InstructionVersion string          `json:"instructionVersion"`
	Message            string          `json:"message"`
	History            []string        `json:"history,omitempty"`
	RequestID          string          `json:"requestId,omitempty"`
	Group              string          `json:"group"`
	Project            json.RawMessage `json:"project"`
	Rules              json.RawMessage `json:"rules"`
	Feedback           string          `json:"feedback,omitempty"`
	Previous           json.RawMessage `json:"previous,omitempty"`
}

var methodPath = regexp.MustCompile("(?i)\\b(GET|HEAD|POST|PUT|PATCH|DELETE|OPTIONS|TRACE)\\s+(/[^\\s\x60\"'<>]*)")

func Generate(ctx context.Context, adapter Adapter, base Pair, in Input) (Result, error) {
	if strings.TrimSpace(in.Message) == "" {
		return Result{}, errors.New("message is required")
	}
	project, diagnostics := format.Decode(base.Project, "tapir.json")
	if diagnostics.HasErrors() {
		return Result{}, diagnosticError(diagnostics)
	}
	rules, err := readRules(base.Rules, project)
	if err != nil {
		return Result{}, err
	}
	groupPath := in.Group
	if groupPath == "" {
		groupPath = "/root"
	}
	group := findGroup(project.Root, groupPath)
	if group == nil {
		return Result{}, fmt.Errorf("unknown group %q", groupPath)
	}
	selected, missing := resolveExplicit(project, in)
	original := base
	imported := false
	if missing != "" && project.Spec.Type == "swagger2" {
		source := in.Swagger
		if source == nil && in.LoadSwagger != nil {
			source, _ = in.LoadSwagger()
		}
		base, project, selected = importSwaggerOperation(base, project, source, missing)
		if selected != "" {
			imported = true
			group = findGroup(project.Root, groupPath)
			missing = ""
		}
	}
	if missing != "" {
		return Result{Mode: "single", Group: groupPath, Cases: []Case{{
			Case: "Target operation", Action: "clarify",
			Question: fmt.Sprintf("Which project operation should I use for %s? Provide its operation ID or Swagger 2.0 contract.", missing),
		}}}, nil
	}
	if adapter == nil {
		return Result{}, errors.New("model adapter is required")
	}

	mask, maskedProject, err := maskProject(base.Project, project)
	if err != nil {
		return Result{}, err
	}
	rulesJSON, err := marshal(rules)
	if err != nil {
		return Result{}, err
	}
	p := prompt{
		Instructions: instructions, InstructionVersion: InstructionVersion,
		Message: mask.redact(in.Message), RequestID: selected, Group: groupPath,
		Project: maskedProject, Rules: mask.redactJSON(rulesJSON),
	}
	for _, message := range in.History {
		p.History = append(p.History, mask.redact(message))
	}

	var validationErrors []string
	for range MaxAttempts {
		payload, err := json.Marshal(p)
		if err != nil {
			return Result{}, err
		}
		answer, err := adapter.Complete(ctx, payload)
		if err != nil {
			return Result{}, fmt.Errorf("%w: %w", ErrProvider, err)
		}
		var response reply
		err = decodeStrict(answer, &response)
		if err == nil {
			if question := lookupQuestion(project, in, selected, response); question != "" {
				return Result{Mode: "single", Group: groupPath, Cases: []Case{{Case: in.Message, Action: "clarify", Question: question}}}, nil
			}
			var result Result
			result, err = build(base, project, group, groupPath, rules, response, selected)
			if err == nil && imported && result.Candidate != nil && result.Mode == "rules" {
				result.Candidate.Project = original.Project
				err = Validate(*result.Candidate)
			}
			if err == nil {
				result.Diagnostics = validationErrors
				return result, nil
			}
		}
		p.Feedback = mask.redact(err.Error())
		validationErrors = append(validationErrors, p.Feedback)
		p.Previous = nil
		if json.Valid(answer) {
			p.Previous = mask.redactJSON(answer)
		}
	}
	return Result{}, fmt.Errorf("model proposal invalid after %d attempts: %s", MaxAttempts, p.Feedback)
}

func resolveExplicit(project *model.Project, in Input) (selected, missing string) {
	if in.RequestID != "" {
		if _, ok := project.Requests[model.RequestID(in.RequestID)]; ok {
			return in.RequestID, ""
		}
		return "", in.RequestID
	}
	if _, ok := project.Requests[model.RequestID(strings.TrimSpace(in.Message))]; ok {
		return strings.TrimSpace(in.Message), ""
	}
	matches := methodPath.FindAllStringSubmatch(in.Message, -1)
	if len(matches) == 1 {
		method, path := strings.ToUpper(matches[0][1]), strings.TrimRight(matches[0][2], ".,;!?):")
		var ids []string
		for id, req := range project.Requests {
			op, ok := req.Operation.(model.HTTPOperation)
			if ok && op.Method == method && op.Path == path {
				ids = append(ids, id.String())
			}
		}
		if len(ids) == 1 {
			return ids[0], ""
		}
		if len(ids) == 0 {
			return "", method + " " + path
		}
	}
	return "", ""
}

func findGroup(root *model.Group, path string) *model.Group {
	parts := strings.Split(path, "/")
	if len(parts) < 2 || parts[0] != "" || root == nil || root.Name != parts[1] {
		return nil
	}
	for _, name := range parts[2:] {
		index := slices.IndexFunc(root.Main.Groups, func(child *model.Group) bool { return child.Name == name })
		if index < 0 {
			return nil
		}
		root = root.Main.Groups[index]
	}
	return root
}

func decodeStrict(data []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	decoder.UseNumber()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return errors.New("expected exactly one JSON document")
	}
	return nil
}

func marshal(value any) ([]byte, error) {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

func diagnosticError(diagnostics diag.List) error {
	var messages []string
	for _, diagnostic := range diagnostics {
		if diagnostic.Severity == diag.Error {
			messages = append(messages, diagnostic.String())
		}
	}
	return errors.New(strings.Join(messages, "\n"))
}

// Validate checks a complete snapshot before it is opened or previewed.
func Validate(base Pair) error {
	project, diagnostics := format.Decode(base.Project, "tapir.json")
	if diagnostics.HasErrors() {
		return diagnosticError(diagnostics)
	}
	_, err := readRules(base.Rules, project)
	return err
}
