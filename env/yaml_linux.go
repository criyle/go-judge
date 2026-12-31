package env

import (
	"bytes"
	"fmt"
	"io"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Both configuration files contain exactly one document. Reject typos
// instead of silently using the zero value of the intended field.
func decodeConfig(input []byte, dst any) error {
	d := yaml.NewDecoder(bytes.NewReader(input))
	d.KnownFields(true)
	if err := d.Decode(dst); err != nil {
		return err
	}
	if err := d.Decode(new(yaml.Node)); err != io.EOF {
		if err != nil {
			return err
		}
		return fmt.Errorf("expected one YAML document")
	}
	return nil
}

// yaml.v3 can truncate floats when decoding into integer fields. Inspect
// the scalar before conversion, including explicit nulls and aliases.
func unsignedField(n *yaml.Node, field string, bits int) (uint64, error) {
	if n.IsZero() {
		return 0, nil
	}
	if n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	if n.Kind == yaml.ScalarNode && n.ShortTag() == "!!int" {
		v, err := strconv.ParseUint(strings.TrimPrefix(n.Value, "+"), 0, bits)
		if err == nil {
			return v, nil
		}
	}
	return 0, fmt.Errorf("line %d: %s must be an unsigned %d-bit integer", n.Line, field, bits)
}
