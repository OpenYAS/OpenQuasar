// Run with go run ./examples/plugins/go-local-status -label "Kitchen station".
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"sync"

	"openquasar/sdk/plugin"
)

type localStatus struct {
	mu    sync.RWMutex
	label string
}

func (*localStatus) ID() string                  { return "local-status" }
func (*localStatus) Name() string                { return "Local status" }
func (*localStatus) Version() string             { return "1.0.0" }
func (*localStatus) Start(context.Context) error { return nil }
func (*localStatus) Stop() error                 { return nil }

func (*localStatus) APIVersion() int { return plugin.APIVersion }

func (*localStatus) Settings() []plugin.Setting {
	return []plugin.Setting{
		{ID: "label", Type: plugin.String, Default: "Station", Description: "Label in the status reply", Runtime: true},
	}
}

func (p *localStatus) ApplySetting(_ string, raw json.RawMessage) error {
	var label string
	if err := json.Unmarshal(raw, &label); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.label = label
	return nil
}

func (p *localStatus) Init(_ context.Context, env plugin.Environment) error {
	env.RegisterCommand("local-status.get", func(context.Context, json.RawMessage) (json.RawMessage, error) {
		p.mu.RLock()
		label := p.label
		p.mu.RUnlock()
		_ = env.EmitEvent("local-status.read", nil)
		return json.Marshal(struct {
			Label string `json:"label"`
		}{Label: label})
	})
	return nil
}

func example(label string) error {
	ctx := context.Background()
	mgr := plugin.NewManager(nil, nil)
	if err := mgr.Register(&localStatus{}); err != nil {
		return err
	}
	raw, _ := json.Marshal(label)
	if err := mgr.ApplySetting("local-status", "label", raw); err != nil {
		return err
	}
	if err := mgr.Start(ctx); err != nil {
		return err
	}
	result, handled, err := mgr.HandleCommand(ctx, "local-status.get", nil)
	stopErr := mgr.Stop()
	if err != nil {
		return err
	}
	if !handled {
		return fmt.Errorf("local-status.get did not register")
	}
	fmt.Printf("local-status.get: %s\n", result)
	return stopErr
}

func main() {
	label := flag.String("label", "Station", "label included in the local status reply")
	flag.Parse()
	if err := example(*label); err != nil {
		log.Fatal(err)
	}
}
