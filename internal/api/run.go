package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/tapirtests/assistant/internal/generation"
	"github.com/tapirtests/core/engine"
	"github.com/tapirtests/core/format"
	"github.com/tapirtests/core/model"
	"github.com/tapirtests/core/model/validate"
	"github.com/tapirtests/core/protocol"
	driver "github.com/tapirtests/core/protocol/http"
	"github.com/tapirtests/core/report"
)

type runOptions struct {
	Version    string         `json:"version"`
	ScenarioID string         `json:"scenarioId,omitempty"`
	RequestID  string         `json:"requestId,omitempty"`
	Inputs     map[string]any `json:"inputs,omitempty"`
	Seed       uint64         `json:"seed,omitempty"`
}
type limitedTransport struct{ transport http.RoundTripper }
type boundedBody struct {
	io.ReadCloser
	remaining int
}

func (b *boundedBody) Read(p []byte) (int, error) {
	if len(p) > b.remaining+1 {
		p = p[:b.remaining+1]
	}
	n, e := b.ReadCloser.Read(p)
	if n > b.remaining {
		return 0, errors.New("response exceeds 2 MiB")
	}
	b.remaining -= n
	return n, e
}
func (t limitedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	res, e := t.transport.RoundTrip(r)
	if e == nil {
		res.Body = &boundedBody{res.Body, 2 << 20}
	}
	return res, e
}
func trial(ctx context.Context, pair generation.Pair, path string, o runOptions) (*report.Run, error) {
	return trialWithTransport(ctx, pair, path, o, http.DefaultTransport)
}

func trialWithTransport(ctx context.Context, pair generation.Pair, path string, o runOptions, transport http.RoundTripper) (*report.Run, error) {
	p, ds := format.Decode(pair.Project, "tapir.json")
	if ds.HasErrors() {
		return nil, fmt.Errorf("invalid project: %v", ds)
	}
	group := p.Root
	for _, part := range strings.Split(strings.TrimPrefix(path, "/root"), "/") {
		if part == "" {
			continue
		}
		var found *model.Group
		for _, c := range group.Main.Groups {
			if c.Name == part {
				found = c
				break
			}
		}
		if found == nil {
			return nil, errors.New("unknown group")
		}
		group = found
	}
	opts := engine.Options{Drivers: protocol.NewRegistry(driver.New(&http.Client{Transport: limitedTransport{transport}})), Target: path, Seed: o.Seed, Env: map[string]string{}}
	for _, decl := range p.Env {
		if strings.HasPrefix(decl.Name, "TAPIR_LLM_") {
			continue
		}
		if v, ok := os.LookupEnv(decl.Name); ok {
			opts.Env[decl.Name] = v
		}
	}
	switch {
	case o.RequestID != "" && o.ScenarioID != "":
		return nil, errors.New("choose one request or scenario")
	case o.RequestID != "":
		id := model.ScenarioID("tapirPreview")
		for p.Scenarios[id] != nil {
			id += "X"
		}
		if p.Scenarios == nil {
			p.Scenarios = map[model.ScenarioID]*model.ScenarioDef{}
		}
		p.Scenarios[id] = &model.ScenarioDef{ID: id, Steps: []model.Step{&model.RequestCall{ID: "preview", RequestID: model.RequestID(o.RequestID), Inputs: o.Inputs}}}
		group.Main.Scenarios = append(group.Main.Scenarios, model.ScenarioCall{ScenarioID: id})
		opts.Target = path + ":" + id.String()
		if ds := validate.Project(p, "tapir.json"); ds.HasErrors() {
			return nil, fmt.Errorf("invalid preview call: %v", ds)
		}
	case o.ScenarioID != "":
		var aliases []string
		for _, section := range [][]model.ScenarioCall{group.Setup, group.Main.Scenarios, group.TearDown} {
			for _, c := range section {
				if c.GetAlias() == o.ScenarioID {
					aliases = []string{c.GetAlias()}
					goto resolved
				}
				if c.ScenarioID.String() == o.ScenarioID {
					aliases = append(aliases, c.GetAlias())
				}
			}
		}
	resolved:
		if len(aliases) != 1 {
			return nil, errors.New("select a unique scenario call in this group by id or alias")
		}
		opts.Target = path + ":" + aliases[0]
		opts.Values = o.Inputs
	default:
		if len(o.Inputs) > 0 {
			return nil, errors.New("inputs require a request or scenario")
		}
	}
	run, err := engine.Run(ctx, p, opts)
	return publicReport(run, err, p, opts.Env)
}
