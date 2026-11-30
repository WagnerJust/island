package island

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
)

// A mount is read-only unless it says "rw": true, so a forgotten key fails
// safe. "ro": true is still accepted, and changes nothing. Three spellings
// are load errors rather than guesses:
//
//   - "ro" and "rw" both true: contradictory.
//   - "ro": false without "rw": true: under the old default it asked for a
//     writable mount; it now means nothing, so the definition is asked to
//     say "rw": true.
//   - any other key, such as "writable": the decoder is strict, here as
//     everywhere else in island.json.

// UnmarshalJSON decodes a mount strictly. A custom decoder doesn't inherit
// the outer decoder's DisallowUnknownFields, so it sets its own.
func (m *Mount) UnmarshalJSON(b []byte) error {
	type plain Mount
	var p plain
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return fmt.Errorf("mount %s: %w", strings.TrimSpace(string(b)), err)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(b, &keys); err != nil {
		return err
	}
	for k, v := range keys {
		// encoding/json matches field names case-insensitively.
		if strings.EqualFold(k, "ro") && strings.TrimSpace(string(v)) == "false" && !p.RW {
			return fmt.Errorf("mount %q: \"ro\": false no longer makes a mount writable; mounts are read-only by default, so say \"rw\": true", p.Src)
		}
	}
	*m = Mount(p)
	return m.validate()
}

func (m Mount) validate() error {
	if m.RO && m.RW {
		return fmt.Errorf("mount %q: \"ro\" and \"rw\" are both set; keep one", m.Src)
	}
	return nil
}

// Writable is whether the session may write through the mount.
func (m Mount) Writable() bool { return m.RW && !m.RO }

// PrintWriteScope writes what a session of s can write to: the working
// directory's mode and every writable mount. Each backend's Check prints it
// first, so the write side of the boundary is visible on every check, not
// only the network side the probes cover.
func PrintWriteScope(w io.Writer, s *Island) error {
	mounts, err := s.ResolveMounts()
	if err != nil {
		return err
	}
	cwd := map[string]string{
		"rw":   "read-write",
		"ro":   "read-only",
		"none": "not mounted",
	}[s.Cwd]
	fmt.Fprintf(w, "  write  working directory: %s (cwd %q)\n", cwd, s.Cwd)
	ro := 0
	for _, m := range mounts {
		if m.RO {
			ro++
			continue
		}
		if m.Src == m.Dst {
			fmt.Fprintf(w, "  write  %s\n", m.Src)
		} else {
			fmt.Fprintf(w, "  write  %s -> %s\n", m.Src, m.Dst)
		}
	}
	if len(mounts) == ro {
		fmt.Fprintf(w, "  write  no mount is writable\n")
	}
	if ro > 0 {
		fmt.Fprintf(w, "  read   %d read-only mount(s)\n", ro)
	}
	return nil
}

// RunCheck is how every command runs a backend's Check: the image the
// sessions run and who builds it (for a backend that runs one), the write
// scope, then the probes. It lives above the backends so none of them can
// leave either out. A missing image fails here, with the build to run,
// rather than later in a probe.
func RunCheck(b Backend, s *Island) error {
	if st, ok := b.(ImageStore); ok {
		if err := PrintImage(os.Stdout, s, st); err != nil {
			return err
		}
	}
	if err := PrintWriteScope(os.Stdout, s); err != nil {
		return err
	}
	return b.Check(s)
}
