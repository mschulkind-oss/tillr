package main

import (
	"github.com/mschulkind-oss/tillr/buildstamp"
	"github.com/mschulkind-oss/tillr/discovery"
)

func tillrLandSchema() discovery.Schema {
	return discovery.Schema{
		SchemaVersion:        discovery.SchemaVersion,
		Name:                 "tillr-land",
		Version:              buildstamp.Read().String(),
		Description:          "Land judged heads onto a trunk under the land lock",
		ReservedMetaCommands: []string{discovery.MetaSchema},
		Commands: []discovery.Command{
			{
				Name:    "pass",
				Group:   "Landing",
				Short:   "Land a head that already has a passing gate.verdict",
				Usage:   "tillr-land pass --store PATH --repo DIR --item ID --run ID --base SHA --head SHA --verdict FILE [flags]",
				Example: "tillr-land pass --store .tillr/state.db --repo . --item item-042 --run run-1 --base main --head HEAD --verdict gate.verdict.json",
			},
			{
				Name:    "one",
				Group:   "Landing",
				Short:   "Gate and land a branch in one command",
				Usage:   "tillr-land one --store PATH --repo DIR --branch REF --gate CMD [--trunk REF] [flags]",
				Example: "tillr-land one --store .tillr/state.db --repo . --branch feat/thing --trunk main --gate 'just gate'",
			},
			{
				Name:    "landing-proof",
				Group:   "Inspection",
				Short:   "Print the gated and landed trees for a trunk commit",
				Usage:   "tillr-land landing-proof --store PATH --trunk-after SHA",
				Example: "tillr-land landing-proof --store .tillr/state.db --trunk-after HEAD",
			},
		},
	}
}
