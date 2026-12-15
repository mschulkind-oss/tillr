package dst

import (
	"reflect"
	"testing"
)

func TestScheduleGeneratorSelectsInDeclaredOrder(t *testing.T) {
	input := []byte{0, 1, 2, 3}
	g, err := NewScheduleGenerator(input, 4, 0)
	if err != nil {
		t.Fatal(err)
	}
	enabled := []Action{
		{Actor: "collector", Op: "collect", Arg: "lane-1"},
		{Actor: "loop", Op: "dispatch", Arg: "item-a"},
		{Actor: "replacement", Op: "scan", Arg: "landing-1"},
	}
	var got []Action
	for range input {
		action, ok, err := g.Next(enabled, nil)
		if err != nil || !ok {
			t.Fatalf("choice: ok=%v err=%v", ok, err)
		}
		got = append(got, action)
	}
	want := []Action{enabled[0], enabled[1], enabled[2], enabled[0]}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("choices = %+v, want %+v", got, want)
	}
	input[0] = 2
	if g.Position() != 4 || g.Choices() != 4 || g.Faults() != 0 {
		t.Fatalf("generator state aliases input or is inaccurate: position=%d choices=%d faults=%d", g.Position(), g.Choices(), g.Faults())
	}
}

func TestScheduleGeneratorStopsAtInputAndStepLimits(t *testing.T) {
	for _, tc := range []struct {
		name         string
		input        []byte
		max          int
		calls        int
		wantChoices  int
		wantPosition int
	}{
		{name: "empty", max: 3},
		{name: "input", input: []byte{1}, max: 3, calls: 2, wantChoices: 1, wantPosition: 1},
		{name: "steps", input: []byte{1, 2}, max: 1, calls: 2, wantChoices: 1, wantPosition: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, err := NewScheduleGenerator(tc.input, tc.max, 0)
			if err != nil {
				t.Fatal(err)
			}
			for i := 0; i < tc.calls; i++ {
				_, _, err = g.Next([]Action{{Actor: "loop", Op: "scan"}}, nil)
				if err != nil {
					t.Fatal(err)
				}
			}
			if g.Choices() != tc.wantChoices || g.Position() != tc.wantPosition {
				t.Fatalf("state = choices:%d position:%d, want %d/%d", g.Choices(), g.Position(), tc.wantChoices, tc.wantPosition)
			}
		})
	}
}

func TestScheduleGeneratorBoundsFaultsWithoutSubstitution(t *testing.T) {
	enabled := []Action{
		{Actor: "loop", Op: "scan"},
		{Actor: "loop", Op: "delay-delivery"},
	}
	isFault := func(action Action) bool { return action.Op == "delay-delivery" }
	g, err := NewScheduleGenerator([]byte{1, 1, 0}, 3, 1)
	if err != nil {
		t.Fatal(err)
	}
	if action, ok, err := g.Next(enabled, isFault); err != nil || !ok || action != enabled[1] {
		t.Fatalf("first fault: action=%+v ok=%v err=%v", action, ok, err)
	}
	if action, ok, err := g.Next(enabled, isFault); err != nil || ok || action != (Action{}) {
		t.Fatalf("over-budget fault: action=%+v ok=%v err=%v", action, ok, err)
	}
	if action, ok, err := g.Next(enabled, isFault); err != nil || ok || action != (Action{}) {
		t.Fatalf("continued after cap: action=%+v ok=%v err=%v", action, ok, err)
	}
	if g.Choices() != 1 || g.Faults() != 1 || g.Position() != 2 {
		t.Fatalf("fault state = choices:%d faults:%d position:%d", g.Choices(), g.Faults(), g.Position())
	}
}

func TestScheduleGeneratorRejectsInvalidRostersAndBounds(t *testing.T) {
	for _, tc := range []struct {
		name        string
		max, faults int
	}{
		{name: "zero choices", max: 0},
		{name: "negative faults", max: 2, faults: -1},
		{name: "too many faults", max: 2, faults: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewScheduleGenerator(nil, tc.max, tc.faults); err == nil {
				t.Fatal("accepted invalid bounds")
			}
		})
	}

	for _, enabled := range [][]Action{
		nil,
		{{Actor: "loop"}},
		{{Actor: "loop", Op: "scan"}, {Actor: "loop", Op: "scan"}},
	} {
		g, err := NewScheduleGenerator([]byte{0}, 1, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := g.Next(enabled, nil); err == nil {
			t.Fatalf("accepted invalid roster %+v", enabled)
		}
		if g.Position() != 0 || g.Choices() != 0 {
			t.Fatalf("invalid roster consumed input: position=%d choices=%d", g.Position(), g.Choices())
		}
	}

	if _, err := NewScheduleGenerator([]byte{0}, 1, 0); err != nil {
		t.Fatal(err)
	}
	g, err := NewScheduleGenerator([]byte{0}, 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := g.Next([]Action{{Actor: "loop", Op: "scan"}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := g.Next(nil, nil); err != nil {
		t.Fatalf("exhausted generator consulted the roster: %v", err)
	}
}

func TestScheduleGeneratorNilReceiver(t *testing.T) {
	var g *ScheduleGenerator
	if _, _, err := g.Next(nil, nil); err == nil {
		t.Fatal("nil generator succeeded")
	}
}
