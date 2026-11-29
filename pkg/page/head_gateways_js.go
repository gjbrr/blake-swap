package page

import (
	"strconv"

	"github.com/gjbrr/blake-swap/pkg/proto"
)

// gatewayCandidate mirrors the worker's view of one gateway a relay lists. The
// page does not parse the worker's text: the candidate list is data, and a
// number formatted for a terminal is not something to re-read here.
type gatewayCandidate struct {
	Gateway string `json:"gateway"`
	Version string `json:"version,omitempty"`
	URI     string `json:"uri"`
	Chain   string `json:"chain"`
	Tip     int64  `json:"tip"`
	Updated int64  `json:"updated_at,omitempty"`
	Chosen  bool   `json:"chosen"`
}

// discoveryView is the head.discover answer.
type discoveryView struct {
	Relay   string                        `json:"relay"`
	ByChain map[string][]gatewayCandidate `json:"by_chain"`
}

// renderGateways fills the two gateway selects from a discovery result.
//
// One candidate per chain is not a choice, so the row stays hidden and the head
// takes the only answer. More than one is the selector: the operator picks, and
// the pick is what Connect head sends. The label carries the tip and the key
// prefix because those are the two facts that make the choice decidable, and
// the highest tip is preselected because a node that is far behind makes the
// wallet re-scan history it already holds.
func renderGateways(result proto.Result) {
	var view discoveryView

	if err := proto.DecodeData(result, &view); err != nil {
		routeText(ElementHeadOut, result.Text, "warn")

		return
	}

	rows := map[string][]gatewayCandidate{
		"btc":   view.ByChain["btc"],
		"blake": view.ByChain["blake"],
	}

	choices := 0

	for chain, selectID := range map[string]string{
		"btc":   SelectHeadBTCGateway,
		"blake": SelectHeadBlakeGW,
	} {
		candidates := rows[chain]

		options := make([][2]string, 0, len(candidates))

		for _, candidate := range candidates {
			label := candidate.Gateway

			if len(label) > 16 {
				label = label[:16]
			}

			label += " · " + chain + " tip " + strconv.FormatInt(candidate.Tip, 10)

			if candidate.Chosen {
				label += " · best"
			}

			options = append(options, [2]string{candidate.URI, label})
		}

		if len(candidates) > 1 {
			choices++
		}

		jsFillSelect(selectID, options)
	}

	if row := element(ElementHeadGateways); !row.IsUndefined() {
		row.Set("hidden", choices == 0)
	}

	routeText(ElementHeadOut, result.Text, "ok")
}
