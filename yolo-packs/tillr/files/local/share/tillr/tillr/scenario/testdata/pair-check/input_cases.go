package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
)

// For these two cases the fixture supplies the input file. The hook reads it
// independently; a digest on a receipt doesn't prove which values were used.
func expectedInputs(dir, item, node string) ([]int, string) {
	if item != "pair-disagree" && item != "pair-wrong-input" {
		return inputs[node], ""
	}
	raw, err := os.ReadFile(filepath.Join(dir, "inputs.json"))
	check(err)
	var in struct {
		Item        string
		Left, Right []int
	}
	check(json.Unmarshal(raw, &in))
	if in.Item != item || len(in.Left) != 2 || len(in.Right) != 2 {
		log.Fatal("invalid pair inputs")
	}
	values := in.Left
	if node == "right" {
		values = in.Right
	}
	return values, fmt.Sprintf("%x", sha256.Sum256(raw))
}

func armReceipt(out, item, node, run string) receipt {
	// The fixture's outputs live under .tillr/loop/<run>/artifacts.
	values, digest := expectedInputs(filepath.Join(out, "../../..", item), item, node)
	if item == "pair-wrong-input" && node == "right" {
		values = []int{10, 7} // Same sum and claimed digest, different operands.
	}
	return receipt{Item: item, Node: node, Run: run, Values: values, InputSHA256: digest,
		Sum: values[0] + values[1], Units: 7}
}
