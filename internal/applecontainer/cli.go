package applecontainer

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
)

// bin is Apple's container CLI.
const bin = "container"

func cli(args ...string) (string, error) {
	var out, errb bytes.Buffer
	cmd := exec.Command(bin, args...)
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("container %s: %s", args[0], errMsg(errb.String(), err))
	}
	return strings.TrimSpace(out.String()), nil
}

// errMsg picks the error out of container's stderr, which also carries
// progress lines like "[3/6] Fetching kernel".
func errMsg(stderr string, err error) string {
	lines := strings.Split(strings.TrimSpace(stderr), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if m, ok := strings.CutPrefix(strings.TrimSpace(lines[i]), "Error: "); ok {
			return m
		}
	}
	if l := strings.TrimSpace(lines[len(lines)-1]); l != "" {
		return l
	}
	return err.Error()
}

// cliStream runs container with output passed straight through, for builds.
func cliStream(args ...string) error {
	cmd := exec.Command(bin, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("container %s: %w", args[0], err)
	}
	return nil
}

type netAttachment struct {
	Network     string `json:"network"`
	IPv4Address string `json:"ipv4Address"`
	IPv4Gateway string `json:"ipv4Gateway"`
}

type containerInfo struct {
	Configuration struct {
		ID     string            `json:"id"`
		Labels map[string]string `json:"labels"`
		// CreationDate is when container made the container (RFC 3339), set
		// before it first starts.
		CreationDate string `json:"creationDate"`
	} `json:"configuration"`
	Status struct {
		State    string          `json:"state"`
		Networks []netAttachment `json:"networks"`
	} `json:"status"`
}

// addr is the container's IPv4 address on network nw, without the prefix.
func (c containerInfo) addr(nw string) string {
	for _, n := range c.Status.Networks {
		if n.Network == nw {
			return strings.SplitN(n.IPv4Address, "/", 2)[0]
		}
	}
	return ""
}

type networkInfo struct {
	Configuration struct {
		Mode   string            `json:"mode"`
		Labels map[string]string `json:"labels"`
	} `json:"configuration"`
	Status struct {
		IPv4Gateway string `json:"ipv4Gateway"`
		IPv4Subnet  string `json:"ipv4Subnet"`
	} `json:"status"`
}

type imageInfo struct {
	Configuration struct {
		Name       string `json:"name"`
		Descriptor struct {
			Digest string `json:"digest"`
		} `json:"descriptor"`
	} `json:"configuration"`
	Variants []struct {
		Platform struct {
			OS           string `json:"os"`
			Architecture string `json:"architecture"`
		} `json:"platform"`
		Config struct {
			Config imageConfig `json:"config"`
			RootFS struct {
				DiffIDs []string `json:"diff_ids"`
			} `json:"rootfs"`
		} `json:"config"`
	} `json:"variants"`
}

type imageConfig struct {
	User       string            `json:"User"`
	WorkingDir string            `json:"WorkingDir"`
	Entrypoint []string          `json:"Entrypoint"`
	Cmd        []string          `json:"Cmd"`
	Labels     map[string]string `json:"Labels"`
}

// linux is the image's linux variant config for this machine's architecture.
func (im imageInfo) linux() (imageConfig, error) {
	cfg, _, err := im.variant()
	return cfg, err
}

// variant is the linux variant's config and its layers' diff IDs.
func (im imageInfo) variant() (imageConfig, []string, error) {
	for _, v := range im.Variants {
		if v.Platform.OS == "linux" && v.Platform.Architecture == runtime.GOARCH {
			return v.Config.Config, v.Config.RootFS.DiffIDs, nil
		}
	}
	return imageConfig{}, nil, fmt.Errorf("image %s has no linux/%s variant", im.Configuration.Name, runtime.GOARCH)
}

func inspect[T any](args ...string) (T, error) {
	var zero T
	out, err := cli(args...)
	if err != nil {
		return zero, err
	}
	var v []T
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		return zero, fmt.Errorf("container %s: %w", strings.Join(args[:2], " "), err)
	}
	if len(v) != 1 {
		return zero, fmt.Errorf("container %s: expected one result, got %d", strings.Join(args, " "), len(v))
	}
	return v[0], nil
}

func inspectContainer(name string) (containerInfo, error) {
	return inspect[containerInfo]("inspect", name)
}

func inspectNetwork(name string) (networkInfo, error) {
	return inspect[networkInfo]("network", "inspect", name)
}

func inspectImage(ref string) (imageInfo, error) {
	return inspect[imageInfo]("image", "inspect", ref)
}

// listContainers lists every container, running or not, with label
// island=name and, if role isn't empty, island.role=role.
func listContainers(name, role string) ([]containerInfo, error) {
	out, err := cli("list", "--all", "--format", "json")
	if err != nil {
		return nil, err
	}
	var all []containerInfo
	if err := json.Unmarshal([]byte(out), &all); err != nil {
		return nil, fmt.Errorf("container list: %w", err)
	}
	var cs []containerInfo
	for _, c := range all {
		l := c.Configuration.Labels
		if l["island"] == name && (role == "" || l["island.role"] == role) {
			cs = append(cs, c)
		}
	}
	return cs, nil
}
