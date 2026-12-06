package generation

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"

	"github.com/tapirtests/core/model"
)

type reuseProof struct {
	CallAlias  string                 `json:"callAlias"`
	CallInputs map[string]model.Value `json:"callInputs,omitempty"`
	Steps      []reuseStep            `json:"steps"`
}

type reuseStep struct {
	StepID    string                 `json:"stepId"`
	RequestID model.RequestID        `json:"requestId"`
	Inputs    map[string]model.Value `json:"inputs,omitempty"`
	Expect    []reuseAssertion       `json:"expect"`
}

type reuseAssertion struct {
	Path  string          `json:"path"`
	Op    model.AssertOp  `json:"op"`
	Value json.RawMessage `json:"value,omitempty"`
}

func findInvocation(group *model.Group, id model.ScenarioID, alias string) *model.ScenarioCall {
	for _, section := range [][]model.ScenarioCall{group.Setup, group.Main.Scenarios, group.TearDown} {
		for _, call := range section {
			if call.ScenarioID == id && (alias == "" || call.GetAlias() == alias) {
				return &call
			}
		}
	}
	return nil
}

func hasTarget(group *model.Group, project *model.Project, scenarioID, target string) bool {
	invocation := findInvocation(group, model.ScenarioID(scenarioID), "")
	if invocation == nil {
		return false
	}
	return slices.ContainsFunc(project.Scenarios[invocation.ScenarioID].Steps, func(step model.Step) bool {
		call := step.(*model.RequestCall)
		return call.RequestID.String() == target && !call.IgnoreError && len(call.Expect) > 0
	})
}

func verifyReuse(group *model.Group, project *model.Project, candidate proposalCase, target string) error {
	proof := candidate.ReuseProof
	if target == "" || proof == nil || proof.CallAlias == "" || len(proof.Steps) == 0 {
		return errors.New("reuse requires a target, an invocation alias and a proof of the covered checks")
	}
	id := model.ScenarioID(candidate.ScenarioID)
	invocation := findInvocation(group, id, proof.CallAlias)
	if invocation == nil {
		return fmt.Errorf("scenario %q has no invocation %q in the selected group", id, proof.CallAlias)
	}
	if !maps.EqualFunc(invocation.Inputs, proof.CallInputs, reflect.DeepEqual) {
		return fmt.Errorf("reuse proof does not match invocation %q inputs", proof.CallAlias)
	}
	steps := project.Scenarios[id].Steps
	next := 0
	targetChecked := false
	for _, witness := range proof.Steps {
		index := slices.IndexFunc(steps[next:], func(step model.Step) bool { return step.StepID() == witness.StepID })
		if index < 0 {
			return fmt.Errorf("reuse proof step %q is missing or out of order", witness.StepID)
		}
		index += next
		next = index + 1
		call := steps[index].(*model.RequestCall)
		if call.RequestID != witness.RequestID || !maps.EqualFunc(call.Inputs, witness.Inputs, reflect.DeepEqual) {
			return fmt.Errorf("reuse proof does not match request or inputs of step %q", witness.StepID)
		}
		for _, asserted := range witness.Expect {
			if call.IgnoreError || !slices.ContainsFunc(call.Expect, asserted.matches) {
				return fmt.Errorf("reuse proof does not match a required assertion in step %q", witness.StepID)
			}
		}
		if call.RequestID.String() == target && len(witness.Expect) > 0 {
			targetChecked = true
		}
	}
	if !targetChecked {
		return fmt.Errorf("reuse proof must include a checked step for target %q", target)
	}
	return nil
}

func (given reuseAssertion) matches(assertion model.Assertion) bool {
	if given.Path != assertion.Path || given.Op != assertion.Op {
		return false
	}
	if assertion.Op == model.OpExists || assertion.Op == model.OpNotExists {
		return len(given.Value) == 0
	}
	var value model.Value
	decoder := json.NewDecoder(bytes.NewReader(given.Value))
	decoder.UseNumber()
	return decoder.Decode(&value) == nil && reflect.DeepEqual(value, assertion.Value)
}
