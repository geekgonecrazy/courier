package config

import (
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// AddressList is one or more listen addresses ("host:port"). In YAML it is
// either a single address, as before ("host:port"), or a list of addresses;
// a single string may also hold several addresses separated by commas.
//
//	Listening on more than one address is how Google sign-in is reached: the
//	sign-in has to be started from a browser on the machine running Courier,
//	which needs a loopback address alongside the usual one.
type AddressList []string

// UnmarshalYAML accepts a scalar or a sequence.
func (a *AddressList) UnmarshalYAML(node *yaml.Node) error {
	if node.Tag == "!!null" {
		// Leave the default in place.
		return nil
	}
	var out AddressList
	switch node.Kind {
	case yaml.SequenceNode:
		for _, item := range node.Content {
			s, err := addressScalar(item)
			if err != nil {
				return err
			}
			out.append(s)
		}
	case yaml.ScalarNode:
		out.append(node.Value)
	default:
		return fmt.Errorf("server.address must be a single address or a list of addresses")
	}
	*a = out
	return nil
}

func addressScalar(node *yaml.Node) (string, error) {
	if node.Kind != yaml.ScalarNode || node.Tag != "!!str" {
		return "", fmt.Errorf("server.address entries must be strings")
	}
	return node.Value, nil
}

// append adds the addresses of a comma-separated value, ignoring blanks.
func (a *AddressList) append(csv string) {
	for _, s := range strings.Split(csv, ",") {
		if s = strings.TrimSpace(s); s != "" {
			*a = append(*a, s)
		}
	}
}

// String lists the addresses comma-separated, for logs and error messages.
func (a AddressList) String() string { return strings.Join(a, ", ") }
