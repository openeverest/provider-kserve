package provider

import (
	oecorev1 "github.com/openeverest/openeverest/api/v2/core/v1"

	"github.com/openeverest/provider-kserve/internal/common"
)

// topologyType is the topology the Instance runs: the one it names, or llm,
// the Provider's defaultTopology, when it names none.
func topologyType(in *oecorev1.Instance) string {
	if t := in.GetTopologyType(); t != "" {
		return t
	}
	return common.TopologyLLM
}
