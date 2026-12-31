package main

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
)

// schemaValidator validates one generated document against the operator's
// schema file. Tests and callers can replace it to avoid an external tool.
type schemaValidator func(ctx context.Context, schemaPath, documentPath string) error

const xmllintCommand = "xmllint"

func validateWithXMLLint(ctx context.Context, schemaPath, documentPath string) error {
	command := exec.CommandContext(ctx, xmllintCommand, "--noout", "--schema", schemaPath, documentPath) //nolint:gosec // operator-supplied paths name the local schema and document
	output, err := command.CombinedOutput()
	if err == nil {
		return nil
	}
	detail := strings.TrimSpace(string(output))
	if detail == "" {
		return fmt.Errorf(xmllintCommand+": %w", err)
	}
	return fmt.Errorf(xmllintCommand+": %w: %s", err, shortDetail(detail))
}
