package drain

import (
	"context"
	"errors"
	"testing"
)

func TestSchemaSkewErrorsDoNotHoldItems(t *testing.T) {
	skewErr := errors.New("/home/agent/.yolo/bin/launch/tillr-item state item-1 landed: exit status 3: tillr-item: store: schema version 10 is newer than supported version 9")
	if !isStoreSchemaNewerError(skewErr) {
		t.Fatalf("isStoreSchemaNewerError(%v) = false, want true", skewErr)
	}
	if isStoreSchemaNewerError(errors.New("ordinary error")) {
		t.Fatal("isStoreSchemaNewerError(ordinary) = true, want false")
	}

	l := &Loop{}
	for _, tc := range []struct {
		name        string
		step        string
		commandStep bool
		err         error
	}{
		{
			name:        "judge sibling schema skew",
			step:        "judge",
			commandStep: true,
			err:         skewErr,
		},
		{
			name: "run start sibling schema skew",
			step: "run",
			err:  &runStartError{ExitError: &ExitError{Code: 3, Msg: "/home/agent/.yolo/bin/launch/tillr-run exec could not run: exit status 3: tillr-run: store: schema version 10 is newer than supported version 9"}, RunID: "run-item-1-a1-n1"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := runCompletion{
				id:          "run-item-1-a1-n1",
				itemID:      "item-1",
				laneID:      "lane-1",
				step:        tc.step,
				commandStep: tc.commandStep,
				outcome:     laneOutcome{err: tc.err},
			}
			if l.holdSettleFailure(c) {
				t.Fatalf("holdSettleFailure(%s) = true, want false so stale loop stops without holding item", tc.name)
			}
		})
	}

	if err := l.holdStageFailed(context.Background(), Decision{ItemID: "item-1", LaneID: "lane-1"}, "stage", skewErr); !errors.Is(err, skewErr) {
		t.Fatalf("holdStageFailed = %v, want %v", err, skewErr)
	}
	if err := l.holdExaminationFailure(context.Background(), Decision{ItemID: "item-1", LaneID: "lane-1"}, nil, "judge", skewErr); !errors.Is(err, skewErr) {
		t.Fatalf("holdExaminationFailure = %v, want %v", err, skewErr)
	}
}
