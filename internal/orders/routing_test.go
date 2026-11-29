package orders

import (
	"context"
	"errors"
	"testing"

	"github.com/actions/scaleset"
)

type lostRoutingResponse struct{ fakeScaleSets }

func (s *lostRoutingResponse) UpdateRunnerScaleSet(ctx context.Context, id int, set *scaleset.RunnerScaleSet) (*scaleset.RunnerScaleSet, error) {
	_, _ = s.fakeScaleSets.UpdateRunnerScaleSet(ctx, id, set)
	return nil, errors.New("response lost after update")
}

func TestRoutingReadbackAndRepeatableRecovery(t *testing.T) {
	ctx := context.Background()
	cfg := Config{ScaleSetName: "linux"}
	change := RoutingChange{ID: 1, Before: []scaleset.Label{{Name: "old"}}, After: []scaleset.Label{{Name: "new"}}}
	client := &lostRoutingResponse{fakeScaleSets{found: &scaleset.RunnerScaleSet{ID: 1, Labels: change.Before}}}
	if err := applyRouting(ctx, client, cfg, change, false); err != nil {
		t.Fatal(err)
	}
	if !sameLabels(client.found.Labels, change.After) {
		t.Fatal("candidate labels not published")
	}
	for range 2 {
		if err := applyRouting(ctx, client, cfg, change, true); err != nil {
			t.Fatal(err)
		}
		if !sameLabels(client.found.Labels, change.Before) {
			t.Fatal("original labels not restored")
		}
	}
	client.found.Labels = []scaleset.Label{{Name: "external"}}
	client.updated = nil
	if err := applyRouting(ctx, client, cfg, change, true); err == nil || client.updated != nil {
		t.Fatal("recovery must leave externally modified labels alone")
	}
}
