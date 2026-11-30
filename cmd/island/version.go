package main

import (
	"encoding/json"
	"fmt"
)

// printJSON prints v as one line of JSON: `version --json` is read by
// another host's binary, which takes its first line.
func printJSON(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	fmt.Println(string(b))
	return nil
}
