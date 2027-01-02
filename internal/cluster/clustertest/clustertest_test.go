package clustertest_test

import (
	"testing"

	"github.com/jwillson/nautikon/internal/cluster/clustertest"
)

func TestServer(t *testing.T) {
	t.Parallel()
	s := clustertest.New(t)
	node := map[string]any{"apiVersion": "v1", "kind": "Node", "metadata": map[string]any{"name": "one"}}
	s.Apply("somebody", node)
	node["status"] = map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "True"}}, "nodeInfo": map[string]any{"architecture": "amd64"}}
	s.Reports(node)
	s.Change("", "node/one", map[string]any{"nodeInfo": map[string]any{"architecture": "arm64"}})
	if got := s.Do("get", "node", "one", "--output=jsonpath={.status.conditions[0].status} {.status.nodeInfo.architecture}"); got != "True arm64" {
		t.Errorf("got %q", got)
	}
}
