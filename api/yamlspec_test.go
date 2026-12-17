package api

import (
	"errors"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// This file contains a small self-contained YAML reader and OpenAPI 3.1
// structural validator. The repository deliberately avoids adding a new module
// dependency just to parse and validate the document.

type yamlParser struct {
	lines []string
	pos   int
}

func parseYAML(data []byte) (any, error) {
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	p := &yamlParser{lines: strings.Split(text, "\n")}
	p.skipIgnored()
	if p.pos >= len(p.lines) {
		return nil, errors.New("empty YAML document")
	}
	indent, err := lineIndent(p.lines[p.pos])
	if err != nil {
		return nil, err
	}
	value, err := p.parseNode(indent)
	if err != nil {
		return nil, err
	}
	p.skipIgnored()
	if p.pos < len(p.lines) {
		return nil, fmt.Errorf("line %d: unexpected trailing content %q", p.pos+1, p.lines[p.pos])
	}
	return value, nil
}

func lineIndent(line string) (int, error) {
	indent := 0
	for _, r := range line {
		switch r {
		case ' ':
			indent++
		case '\t':
			return 0, errors.New("tab indentation is not supported")
		default:
			return indent, nil
		}
	}
	return indent, nil
}

func (p *yamlParser) skipIgnored() {
	for p.pos < len(p.lines) {
		trimmed := strings.TrimSpace(p.lines[p.pos])
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			p.pos++
			continue
		}
		return
	}
}

func (p *yamlParser) parseNode(indent int) (any, error) {
	p.skipIgnored()
	if p.pos >= len(p.lines) {
		return nil, nil
	}
	currentIndent, err := lineIndent(p.lines[p.pos])
	if err != nil {
		return nil, err
	}
	if currentIndent < indent {
		return nil, nil
	}
	if currentIndent != indent {
		return nil, fmt.Errorf("line %d: indentation %d does not match expected %d", p.pos+1, currentIndent, indent)
	}
	trimmed := strings.TrimSpace(p.lines[p.pos])
	if trimmed == "-" || strings.HasPrefix(trimmed, "- ") {
		return p.parseSequence(indent)
	}
	return p.parseMapping(indent)
}

func (p *yamlParser) parseMapping(indent int) (map[string]any, error) {
	out := make(map[string]any)
	for {
		p.skipIgnored()
		if p.pos >= len(p.lines) {
			return out, nil
		}
		line := p.lines[p.pos]
		currentIndent, err := lineIndent(line)
		if err != nil {
			return nil, err
		}
		if currentIndent < indent {
			return out, nil
		}
		if currentIndent != indent {
			return nil, fmt.Errorf("line %d: unexpected indentation %d in mapping at %d", p.pos+1, currentIndent, indent)
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "-" || strings.HasPrefix(trimmed, "- ") {
			return nil, fmt.Errorf("line %d: sequence entry inside mapping at indent %d", p.pos+1, indent)
		}
		if err := p.parseMapEntry(out, indent, trimmed); err != nil {
			return nil, err
		}
	}
}

func (p *yamlParser) parseMapEntry(out map[string]any, indent int, text string) error {
	key, rest, ok := splitMappingEntry(text)
	if !ok {
		return fmt.Errorf("line %d: expected mapping entry, got %q", p.pos+1, text)
	}
	key = strings.TrimSpace(unquoteKey(key))
	p.pos++
	rest = strings.TrimSpace(rest)
	var value any
	var err error
	switch rest {
	case "":
		p.skipIgnored()
		if p.pos < len(p.lines) {
			nextIndent, indentErr := lineIndent(p.lines[p.pos])
			if indentErr != nil {
				return indentErr
			}
			if nextIndent > indent {
				value, err = p.parseNode(nextIndent)
			}
		}
	case "|", "|-", ">", ">-":
		value = p.parseBlockScalar(indent, rest)
	default:
		value, err = parseInlineValue(rest)
	}
	if err != nil {
		return err
	}
	if _, exists := out[key]; exists {
		return fmt.Errorf("line %d: duplicate mapping key %q", p.pos, key)
	}
	out[key] = value
	return nil
}

func (p *yamlParser) parseBlockScalar(parentIndent int, marker string) string {
	var lines []string
	contentIndent := -1
	for p.pos < len(p.lines) {
		line := p.lines[p.pos]
		if strings.TrimSpace(line) == "" {
			lines = append(lines, "")
			p.pos++
			continue
		}
		indent, err := lineIndent(line)
		if err != nil || indent <= parentIndent {
			break
		}
		if contentIndent == -1 {
			contentIndent = indent
		}
		if indent < contentIndent {
			break
		}
		lines = append(lines, line[contentIndent:])
		p.pos++
	}
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	text := strings.Join(lines, "\n")
	if !strings.HasSuffix(marker, "-") && text != "" {
		text += "\n"
	}
	return text
}

func (p *yamlParser) parseSequence(indent int) ([]any, error) {
	var out []any
	for {
		p.skipIgnored()
		if p.pos >= len(p.lines) {
			return out, nil
		}
		line := p.lines[p.pos]
		currentIndent, err := lineIndent(line)
		if err != nil {
			return nil, err
		}
		if currentIndent < indent {
			return out, nil
		}
		if currentIndent != indent {
			return nil, fmt.Errorf("line %d: unexpected indentation %d in sequence at %d", p.pos+1, currentIndent, indent)
		}
		trimmed := strings.TrimSpace(line)
		if trimmed != "-" && !strings.HasPrefix(trimmed, "- ") {
			return out, nil
		}
		rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "-"))
		p.pos++
		if rest == "" {
			p.skipIgnored()
			if p.pos < len(p.lines) {
				nextIndent, indentErr := lineIndent(p.lines[p.pos])
				if indentErr != nil {
					return nil, indentErr
				}
				if nextIndent > indent {
					value, parseErr := p.parseNode(nextIndent)
					if parseErr != nil {
						return nil, parseErr
					}
					out = append(out, value)
					continue
				}
			}
			out = append(out, nil)
			continue
		}
		if strings.HasPrefix(rest, "{") || strings.HasPrefix(rest, "[") {
			value, parseErr := parseInlineValue(rest)
			if parseErr != nil {
				return nil, parseErr
			}
			out = append(out, value)
			continue
		}
		if key, valueText, ok := splitMappingEntry(rest); ok {
			item := make(map[string]any)
			if err := p.parseMapEntryText(item, indent+2, key, valueText); err != nil {
				return nil, err
			}
			if err := p.parseMappingContinuation(item, indent+2); err != nil {
				return nil, err
			}
			out = append(out, item)
			continue
		}
		value, parseErr := parseScalar(rest)
		if parseErr != nil {
			return nil, parseErr
		}
		out = append(out, value)
	}
}

func (p *yamlParser) parseMapEntryText(out map[string]any, indent int, rawKey, rest string) error {
	key := strings.TrimSpace(unquoteKey(rawKey))
	rest = strings.TrimSpace(rest)
	var value any
	var err error
	switch rest {
	case "":
		p.skipIgnored()
		if p.pos < len(p.lines) {
			nextIndent, indentErr := lineIndent(p.lines[p.pos])
			if indentErr != nil {
				return indentErr
			}
			if nextIndent > indent {
				value, err = p.parseNode(nextIndent)
			}
		}
	case "|", "|-", ">", ">-":
		value = p.parseBlockScalar(indent-2, rest)
	default:
		value, err = parseInlineValue(rest)
	}
	if err != nil {
		return err
	}
	out[key] = value
	return nil
}

func (p *yamlParser) parseMappingContinuation(out map[string]any, indent int) error {
	for {
		p.skipIgnored()
		if p.pos >= len(p.lines) {
			return nil
		}
		line := p.lines[p.pos]
		currentIndent, err := lineIndent(line)
		if err != nil {
			return err
		}
		if currentIndent < indent {
			return nil
		}
		if currentIndent != indent {
			return fmt.Errorf("line %d: unexpected indentation %d in sequence mapping at %d", p.pos+1, currentIndent, indent)
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "-" || strings.HasPrefix(trimmed, "- ") {
			return nil
		}
		key, rest, ok := splitMappingEntry(trimmed)
		if !ok {
			return fmt.Errorf("line %d: expected mapping entry, got %q", p.pos+1, trimmed)
		}
		p.pos++
		key = strings.TrimSpace(unquoteKey(key))
		rest = strings.TrimSpace(rest)
		var value any
		switch rest {
		case "":
			p.skipIgnored()
			if p.pos < len(p.lines) {
				nextIndent, indentErr := lineIndent(p.lines[p.pos])
				if indentErr != nil {
					return indentErr
				}
				if nextIndent > indent {
					value, err = p.parseNode(nextIndent)
					if err != nil {
						return err
					}
				}
			}
		case "|", "|-", ">", ">-":
			value = p.parseBlockScalar(indent, rest)
		default:
			value, err = parseInlineValue(rest)
			if err != nil {
				return err
			}
		}
		if _, exists := out[key]; exists {
			return fmt.Errorf("line %d: duplicate mapping key %q", p.pos, key)
		}
		out[key] = value
	}
}

func splitMappingEntry(text string) (string, string, bool) {
	inSingle, inDouble := false, false
	depth := 0
	for i, r := range text {
		switch r {
		case '\'':
			if !inDouble {
				inSingle = !inSingle
			}
		case '"':
			if !inSingle {
				inDouble = !inDouble
			}
		case '{', '[':
			if !inSingle && !inDouble {
				depth++
			}
		case '}', ']':
			if !inSingle && !inDouble && depth > 0 {
				depth--
			}
		case ':':
			if !inSingle && !inDouble && depth == 0 {
				return text[:i], text[i+1:], true
			}
		}
	}
	return "", "", false
}

func unquoteKey(text string) string {
	text = strings.TrimSpace(text)
	if len(text) >= 2 && text[0] == '\'' && text[len(text)-1] == '\'' {
		return strings.ReplaceAll(text[1:len(text)-1], "''", "'")
	}
	if len(text) >= 2 && text[0] == '"' && text[len(text)-1] == '"' {
		if value, err := strconv.Unquote(text); err == nil {
			return value
		}
	}
	return text
}

func parseInlineValue(text string) (any, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, nil
	}
	if text[0] == '{' || text[0] == '[' {
		fp := &flowParser{text: text}
		value, err := fp.parseValue()
		if err != nil {
			return nil, err
		}
		fp.skipSpaces()
		if fp.pos != len(fp.text) {
			return nil, fmt.Errorf("unexpected trailing flow content %q", fp.text[fp.pos:])
		}
		return value, nil
	}
	return parseScalar(text)
}

func parseScalar(text string) (any, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, nil
	}
	if len(text) >= 2 && text[0] == '\'' && text[len(text)-1] == '\'' {
		return strings.ReplaceAll(text[1:len(text)-1], "''", "'"), nil
	}
	if len(text) >= 2 && text[0] == '"' && text[len(text)-1] == '"' {
		value, err := strconv.Unquote(text)
		if err != nil {
			return nil, fmt.Errorf("invalid double-quoted scalar %q: %w", text, err)
		}
		return value, nil
	}
	switch text {
	case "true":
		return true, nil
	case "false":
		return false, nil
	case "null", "~":
		return nil, nil
	}
	if integerPattern.MatchString(text) {
		value, err := strconv.Atoi(text)
		if err == nil {
			return value, nil
		}
	}
	return text, nil
}

var integerPattern = regexp.MustCompile(`^-?(0|[1-9][0-9]*)$`)

type flowParser struct {
	text string
	pos  int
}

func (f *flowParser) skipSpaces() {
	for f.pos < len(f.text) && (f.text[f.pos] == ' ' || f.text[f.pos] == '\t') {
		f.pos++
	}
}

func (f *flowParser) parseValue() (any, error) {
	f.skipSpaces()
	if f.pos >= len(f.text) {
		return nil, errors.New("unexpected end of flow value")
	}
	switch f.text[f.pos] {
	case '{':
		return f.parseMap()
	case '[':
		return f.parseList()
	case '\'', '"':
		return f.parseQuoted()
	default:
		start := f.pos
		for f.pos < len(f.text) && !strings.ContainsRune(",]}", rune(f.text[f.pos])) {
			f.pos++
		}
		return parseScalar(strings.TrimSpace(f.text[start:f.pos]))
	}
}

func (f *flowParser) parseQuoted() (any, error) {
	quote := f.text[f.pos]
	start := f.pos
	f.pos++
	for f.pos < len(f.text) {
		ch := f.text[f.pos]
		if ch == quote {
			if quote == '\'' && f.pos+1 < len(f.text) && f.text[f.pos+1] == '\'' {
				f.pos += 2
				continue
			}
			f.pos++
			return parseScalar(f.text[start:f.pos])
		}
		if ch == '\\' && quote == '"' && f.pos+1 < len(f.text) {
			f.pos += 2
			continue
		}
		f.pos++
	}
	return nil, fmt.Errorf("unterminated quoted scalar %q", f.text[start:])
}

func (f *flowParser) parseMap() (map[string]any, error) {
	f.pos++
	out := make(map[string]any)
	for {
		f.skipSpaces()
		if f.pos >= len(f.text) {
			return nil, errors.New("unterminated flow mapping")
		}
		if f.text[f.pos] == '}' {
			f.pos++
			return out, nil
		}
		var key string
		if f.text[f.pos] == '\'' || f.text[f.pos] == '"' {
			value, err := f.parseQuoted()
			if err != nil {
				return nil, err
			}
			key, _ = value.(string)
		} else {
			start := f.pos
			for f.pos < len(f.text) && f.text[f.pos] != ':' && f.text[f.pos] != '}' && f.text[f.pos] != ',' {
				f.pos++
			}
			if f.pos >= len(f.text) || f.text[f.pos] != ':' {
				return nil, fmt.Errorf("flow mapping key missing colon near %q", f.text[start:])
			}
			key = strings.TrimSpace(f.text[start:f.pos])
		}
		f.skipSpaces()
		if f.pos >= len(f.text) || f.text[f.pos] != ':' {
			return nil, fmt.Errorf("flow mapping key %q missing colon", key)
		}
		f.pos++
		value, err := f.parseValue()
		if err != nil {
			return nil, err
		}
		out[key] = value
		f.skipSpaces()
		if f.pos >= len(f.text) {
			return nil, errors.New("unterminated flow mapping")
		}
		switch f.text[f.pos] {
		case ',':
			f.pos++
		case '}':
			f.pos++
			return out, nil
		default:
			return nil, fmt.Errorf("unexpected character %q in flow mapping", f.text[f.pos])
		}
	}
}

func (f *flowParser) parseList() ([]any, error) {
	f.pos++
	out := make([]any, 0)
	for {
		f.skipSpaces()
		if f.pos >= len(f.text) {
			return nil, errors.New("unterminated flow sequence")
		}
		if f.text[f.pos] == ']' {
			f.pos++
			return out, nil
		}
		value, err := f.parseValue()
		if err != nil {
			return nil, err
		}
		out = append(out, value)
		f.skipSpaces()
		if f.pos >= len(f.text) {
			return nil, errors.New("unterminated flow sequence")
		}
		switch f.text[f.pos] {
		case ',':
			f.pos++
		case ']':
			f.pos++
			return out, nil
		default:
			return nil, fmt.Errorf("unexpected character %q in flow sequence", f.text[f.pos])
		}
	}
}

var (
	openAPIVersionPattern = regexp.MustCompile(`^3\.1\.[0-9]+$`)
	responseStatusPattern = regexp.MustCompile(`^([1-5][0-9][0-9]|[1-5]XX|default)$`)
	dateOnlyPattern       = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)
)

func parseOpenAPISpec(t *testing.T) map[string]any {
	t.Helper()
	value, err := parseYAML(OpenAPI())
	if err != nil {
		t.Fatalf("parse OpenAPI YAML: %v", err)
	}
	spec := asMap(t, value)
	validateOpenAPIDocument(t, spec)
	return spec
}

func validateOpenAPIDocument(t *testing.T, spec map[string]any) {
	t.Helper()
	errs := openAPIValidationErrors(spec)
	if len(errs) > 0 {
		for _, err := range errs {
			t.Errorf("OpenAPI validation error: %s", err)
		}
		t.Fatalf("OpenAPI document failed validation with %d error(s)", len(errs))
	}
}

func openAPIValidationErrors(spec map[string]any) []string {
	var errs []string
	add := func(format string, args ...any) {
		errs = append(errs, fmt.Sprintf(format, args...))
	}
	validateOpenAPIRoot(spec, add)
	return errs
}

type addError func(format string, args ...any)

func validateOpenAPIRoot(spec map[string]any, add addError) {
	allowedRoot := map[string]bool{
		"openapi": true, "info": true, "jsonSchemaDialect": true, "servers": true,
		"paths": true, "webhooks": true, "components": true, "security": true,
		"tags": true, "externalDocs": true,
	}
	for key := range spec {
		if !allowedRoot[key] && !strings.HasPrefix(key, "x-") {
			add("root: unexpected OpenAPI field %q", key)
		}
	}
	version, ok := spec["openapi"].(string)
	if !ok || !openAPIVersionPattern.MatchString(version) {
		add("root.openapi: expected an OpenAPI 3.1.x version string, got %v", spec["openapi"])
	}
	info, ok := spec["info"].(map[string]any)
	if !ok {
		add("root.info: required object missing")
	} else {
		validateInfo(info, add)
	}
	tagNames := validateTags(spec["tags"], add)
	validateServers(spec["servers"], add)
	validateExternalDocs(spec["externalDocs"], "root.externalDocs", add)

	components, _ := spec["components"].(map[string]any)
	schemeNames := map[string]bool{}
	if components != nil {
		schemeNames = validateComponents(spec, components, add)
	}
	validateSecurity(spec["security"], schemeNames, "root.security", add)

	paths, ok := spec["paths"].(map[string]any)
	if !ok || len(paths) == 0 {
		add("root.paths: required non-empty object missing")
		return
	}
	for path, rawItem := range paths {
		if !strings.HasPrefix(path, "/") {
			add("paths[%q]: path must start with /", path)
		}
		item, ok := rawItem.(map[string]any)
		if !ok {
			add("paths[%q]: path item must be an object", path)
			continue
		}
		validatePathItem(spec, path, item, tagNames, add)
	}
}

func validateInfo(info map[string]any, add addError) {
	allowed := map[string]bool{
		"title": true, "summary": true, "description": true, "termsOfService": true,
		"contact": true, "license": true, "version": true,
	}
	for key := range info {
		if !allowed[key] && !strings.HasPrefix(key, "x-") {
			add("info: unexpected field %q", key)
		}
	}
	if title, ok := info["title"].(string); !ok || strings.TrimSpace(title) == "" {
		add("info.title: required non-empty string missing")
	}
	if version, ok := info["version"].(string); !ok || strings.TrimSpace(version) == "" {
		add("info.version: required non-empty string missing")
	}
	for _, key := range []string{"summary", "description", "termsOfService"} {
		if value, exists := info[key]; exists {
			if _, ok := value.(string); !ok {
				add("info.%s: must be a string", key)
			}
		}
	}
	if raw, exists := info["license"]; exists {
		license, ok := raw.(map[string]any)
		if !ok {
			add("info.license: must be an object")
		} else {
			if name, ok := license["name"].(string); !ok || name == "" {
				add("info.license.name: required non-empty string missing")
			}
			for key := range license {
				if key != "name" && key != "identifier" && key != "url" {
					add("info.license: unexpected field %q", key)
				}
			}
		}
	}
}

func validateTags(raw any, add addError) map[string]bool {
	names := map[string]bool{}
	if raw == nil {
		return names
	}
	tags, ok := raw.([]any)
	if !ok {
		add("root.tags: must be an array")
		return names
	}
	for index, entry := range tags {
		tag, ok := entry.(map[string]any)
		if !ok {
			add("tags[%d]: must be an object", index)
			continue
		}
		name, ok := tag["name"].(string)
		if !ok || name == "" {
			add("tags[%d].name: required non-empty string missing", index)
			continue
		}
		if names[name] {
			add("tags[%d].name: duplicate tag %q", index, name)
		}
		names[name] = true
		for key := range tag {
			if key != "name" && key != "description" && key != "externalDocs" && !strings.HasPrefix(key, "x-") {
				add("tags[%d]: unexpected field %q", index, key)
			}
		}
	}
	return names
}

func validateServers(raw any, add addError) {
	if raw == nil {
		return
	}
	servers, ok := raw.([]any)
	if !ok {
		add("root.servers: must be an array")
		return
	}
	for index, entry := range servers {
		server, ok := entry.(map[string]any)
		if !ok {
			add("servers[%d]: must be an object", index)
			continue
		}
		if url, ok := server["url"].(string); !ok || url == "" {
			add("servers[%d].url: required non-empty string missing", index)
		}
	}
}

func validateExternalDocs(raw any, path string, add addError) {
	if raw == nil {
		return
	}
	doc, ok := raw.(map[string]any)
	if !ok {
		add("%s: must be an object", path)
		return
	}
	if url, ok := doc["url"].(string); !ok || url == "" {
		add("%s.url: required non-empty string missing", path)
	}
}

func validateSecurity(raw any, schemes map[string]bool, path string, add addError) {
	if raw == nil {
		return
	}
	list, ok := raw.([]any)
	if !ok {
		add("%s: must be an array", path)
		return
	}
	for index, entry := range list {
		requirement, ok := entry.(map[string]any)
		if !ok {
			add("%s[%d]: must be an object", path, index)
			continue
		}
		for name, scopes := range requirement {
			if len(schemes) > 0 && !schemes[name] {
				add("%s[%d]: unknown security scheme %q", path, index, name)
			}
			if _, ok := scopes.([]any); !ok {
				add("%s[%d].%s: scopes must be an array", path, index, name)
			}
		}
	}
}

func validateComponents(spec map[string]any, components map[string]any, add addError) map[string]bool {
	allowed := map[string]bool{
		"schemas": true, "responses": true, "parameters": true, "examples": true,
		"requestBodies": true, "headers": true, "securitySchemes": true,
		"links": true, "callbacks": true, "pathItems": true,
	}
	for key := range components {
		if !allowed[key] && !strings.HasPrefix(key, "x-") {
			add("components: unexpected field %q", key)
		}
	}
	schemeNames := map[string]bool{}
	if raw, ok := components["securitySchemes"]; ok {
		schemes, ok := raw.(map[string]any)
		if !ok {
			add("components.securitySchemes: must be an object")
		} else {
			for name, rawScheme := range schemes {
				scheme, ok := rawScheme.(map[string]any)
				if !ok {
					add("components.securitySchemes[%q]: must be an object", name)
					continue
				}
				schemeType, _ := scheme["type"].(string)
				switch schemeType {
				case "apiKey":
					if schemeName, _ := scheme["name"].(string); schemeName == "" {
						add("components.securitySchemes[%q].name: required for apiKey", name)
					}
					in, _ := scheme["in"].(string)
					if in != "header" && in != "query" && in != "cookie" {
						add("components.securitySchemes[%q].in: must be header, query or cookie", name)
					}
				case "http", "oauth2", "openIdConnect", "mutualTLS":
				default:
					add("components.securitySchemes[%q].type: invalid or missing type %q", name, schemeType)
				}
				schemeNames[name] = true
			}
		}
	}
	if raw, ok := components["schemas"]; ok {
		schemas, ok := raw.(map[string]any)
		if !ok {
			add("components.schemas: must be an object")
		} else {
			for name, rawSchema := range schemas {
				schema, ok := rawSchema.(map[string]any)
				if !ok {
					add("components.schemas[%q]: must be an object", name)
					continue
				}
				validateSchema(spec, schema, "components.schemas."+name, 0, map[string]bool{}, add)
			}
		}
	}
	if raw, ok := components["parameters"]; ok {
		params, ok := raw.(map[string]any)
		if !ok {
			add("components.parameters: must be an object")
		} else {
			for name, rawParam := range params {
				param, ok := rawParam.(map[string]any)
				if !ok {
					add("components.parameters[%q]: must be an object", name)
					continue
				}
				validateParameter(spec, param, "components.parameters."+name, add)
			}
		}
	}
	if raw, ok := components["responses"]; ok {
		responses, ok := raw.(map[string]any)
		if !ok {
			add("components.responses: must be an object")
		} else {
			for name, rawResponse := range responses {
				response, ok := rawResponse.(map[string]any)
				if !ok {
					add("components.responses[%q]: must be an object", name)
					continue
				}
				validateResponse(spec, response, "components.responses."+name, add)
			}
		}
	}
	if raw, ok := components["examples"]; ok {
		examples, ok := raw.(map[string]any)
		if !ok {
			add("components.examples: must be an object")
		} else {
			for name, rawExample := range examples {
				example, ok := rawExample.(map[string]any)
				if !ok {
					add("components.examples[%q]: must be an object", name)
					continue
				}
				if ref, ok := example["$ref"].(string); ok {
					if _, err := resolveLocalRefErr(spec, ref); err != nil {
						add("components.examples[%q].$ref: %v", name, err)
					}
					continue
				}
				if _, hasValue := example["value"]; !hasValue {
					if _, hasExternal := example["externalValue"]; !hasExternal {
						add("components.examples[%q]: requires value or externalValue", name)
					}
				}
			}
		}
	}
	return schemeNames
}

func validatePathItem(spec map[string]any, path string, item map[string]any, tags map[string]bool, add addError) {
	methods := []string{"get", "put", "post", "delete", "options", "head", "patch", "trace"}
	hasOperation := false
	for key := range item {
		if key == "summary" || key == "description" || key == "servers" || key == "parameters" || key == "$ref" || strings.HasPrefix(key, "x-") {
			continue
		}
		isMethod := false
		for _, method := range methods {
			if key == method {
				isMethod = true
				break
			}
		}
		if !isMethod {
			add("paths[%q]: unexpected path item field %q", path, key)
		}
	}
	if raw, ok := item["parameters"]; ok {
		validateParameterList(spec, raw, "paths["+path+"].parameters", add)
	}
	for _, method := range methods {
		rawOp, exists := item[method]
		if !exists {
			continue
		}
		hasOperation = true
		op, ok := rawOp.(map[string]any)
		if !ok {
			add("paths[%q].%s: operation must be an object", path, method)
			continue
		}
		validateOperation(spec, path, method, item, op, tags, add)
	}
	if !hasOperation {
		add("paths[%q]: path item declares no operation", path)
	}
}

func validateParameterList(spec map[string]any, raw any, path string, add addError) {
	list, ok := raw.([]any)
	if !ok {
		add("%s: must be an array", path)
		return
	}
	for index, entry := range list {
		param, ok := entry.(map[string]any)
		if !ok {
			add("%s[%d]: must be an object", path, index)
			continue
		}
		if ref, ok := param["$ref"].(string); ok {
			resolved, err := resolveLocalRefErr(spec, ref)
			if err != nil {
				add("%s[%d].$ref: %v", path, index, err)
				continue
			}
			resolvedMap, ok := resolved.(map[string]any)
			if !ok {
				add("%s[%d].$ref: target is not an object", path, index)
				continue
			}
			param = resolvedMap
		}
		validateParameter(spec, param, fmt.Sprintf("%s[%d]", path, index), add)
	}
}

func validateParameter(spec map[string]any, param map[string]any, path string, add addError) {
	if ref, ok := param["$ref"].(string); ok {
		resolved, err := resolveLocalRefErr(spec, ref)
		if err != nil {
			add("%s.$ref: %v", path, err)
			return
		}
		resolvedMap, ok := resolved.(map[string]any)
		if !ok {
			add("%s.$ref: target is not an object", path)
			return
		}
		validateParameter(spec, resolvedMap, path, add)
		return
	}
	if name, ok := param["name"].(string); !ok || name == "" {
		add("%s.name: required non-empty string missing", path)
	}
	in, _ := param["in"].(string)
	switch in {
	case "query", "header", "path", "cookie":
	default:
		add("%s.in: must be query, header, path or cookie", path)
	}
	if in == "path" {
		if required, _ := param["required"].(bool); !required {
			add("%s: path parameter must declare required true", path)
		}
	}
	if _, hasSchema := param["schema"]; !hasSchema {
		if _, hasContent := param["content"]; !hasContent {
			add("%s: parameter requires schema or content", path)
		}
	}
	if rawSchema, ok := param["schema"]; ok {
		schema, ok := rawSchema.(map[string]any)
		if !ok {
			add("%s.schema: must be an object", path)
		} else {
			validateSchema(spec, schema, path+".schema", 0, map[string]bool{}, add)
		}
	}
}

func validateOperation(spec map[string]any, path, method string, item, op map[string]any, tags map[string]bool, add addError) {
	opPath := fmt.Sprintf("paths[%q].%s", path, method)
	allowed := map[string]bool{
		"tags": true, "summary": true, "description": true, "externalDocs": true,
		"operationId": true, "parameters": true, "requestBody": true,
		"responses": true, "callbacks": true, "deprecated": true,
		"security": true, "servers": true,
	}
	for key := range op {
		if !allowed[key] && !strings.HasPrefix(key, "x-") {
			add("%s: unexpected operation field %q", opPath, key)
		}
	}
	opID, ok := op["operationId"].(string)
	if !ok || strings.TrimSpace(opID) == "" {
		add("%s.operationId: required non-empty string missing", opPath)
	}
	if rawTags, ok := op["tags"]; ok {
		list, ok := rawTags.([]any)
		if !ok {
			add("%s.tags: must be an array", opPath)
		} else {
			for index, rawTag := range list {
				name, ok := rawTag.(string)
				if !ok || name == "" {
					add("%s.tags[%d]: must be a non-empty string", opPath, index)
					continue
				}
				if len(tags) > 0 && !tags[name] {
					add("%s.tags[%d]: tag %q is not declared in root tags", opPath, index, name)
				}
			}
		}
	}
	for _, key := range []string{"summary", "description"} {
		if value, exists := op[key]; exists {
			if _, ok := value.(string); !ok {
				add("%s.%s: must be a string", opPath, key)
			}
		}
	}
	if raw, ok := op["parameters"]; ok {
		validateParameterList(spec, raw, opPath+".parameters", add)
	}
	pathParamNames := map[string]bool{}
	for _, list := range []any{item["parameters"], op["parameters"]} {
		if list == nil {
			continue
		}
		entries, _ := list.([]any)
		for _, entry := range entries {
			param, ok := entry.(map[string]any)
			if !ok {
				continue
			}
			if ref, ok := param["$ref"].(string); ok {
				resolved, err := resolveLocalRefErr(spec, ref)
				if err != nil {
					continue
				}
				param, _ = resolved.(map[string]any)
			}
			if param == nil {
				continue
			}
			if param["in"] == "path" {
				if name, ok := param["name"].(string); ok {
					pathParamNames[name] = true
				}
			}
		}
	}
	for _, name := range pathParams(path) {
		if !pathParamNames[name] {
			add("%s: path template parameter {%s} is not declared", opPath, name)
		}
	}
	if rawBody, ok := op["requestBody"]; ok {
		validateRequestBody(spec, rawBody, opPath+".requestBody", add)
	}
	if rawResponses, ok := op["responses"]; ok {
		responses, ok := rawResponses.(map[string]any)
		if !ok || len(responses) == 0 {
			add("%s.responses: required non-empty object missing", opPath)
		} else {
			for status, rawResponse := range responses {
				if !responseStatusPattern.MatchString(status) {
					add("%s.responses[%q]: invalid response status key", opPath, status)
				}
				validateResponseReference(spec, rawResponse, fmt.Sprintf("%s.responses[%q]", opPath, status), add)
			}
		}
	} else {
		add("%s.responses: required non-empty object missing", opPath)
	}
	validateSecurity(op["security"], map[string]bool{"SyntheticPrincipal": true}, opPath+".security", add)
}

func validateRequestBody(spec map[string]any, raw any, path string, add addError) {
	body, ok := raw.(map[string]any)
	if !ok {
		add("%s: must be an object", path)
		return
	}
	if ref, ok := body["$ref"].(string); ok {
		if _, err := resolveLocalRefErr(spec, ref); err != nil {
			add("%s.$ref: %v", path, err)
		}
		return
	}
	rawContent, ok := body["content"]
	if !ok {
		add("%s.content: required object missing", path)
		return
	}
	content, ok := rawContent.(map[string]any)
	if !ok || len(content) == 0 {
		add("%s.content: must be a non-empty object", path)
		return
	}
	for mediaType, rawMedia := range content {
		media, ok := rawMedia.(map[string]any)
		if !ok {
			add("%s.content[%q]: media type object must be an object", path, mediaType)
			continue
		}
		if rawSchema, ok := media["schema"]; ok {
			schema, ok := rawSchema.(map[string]any)
			if !ok {
				add("%s.content[%q].schema: must be an object", path, mediaType)
			} else {
				validateSchema(spec, schema, path+".content["+mediaType+"].schema", 0, map[string]bool{}, add)
			}
		}
		validateExamples(spec, media, path+".content["+mediaType+"].examples", add)
	}
}

func validateExamples(spec map[string]any, media map[string]any, path string, add addError) {
	raw, ok := media["examples"]
	if !ok {
		return
	}
	examples, ok := raw.(map[string]any)
	if !ok {
		add("%s: must be an object", path)
		return
	}
	for name, rawEntry := range examples {
		entry, ok := rawEntry.(map[string]any)
		if !ok {
			add("%s[%q]: must be an object", path, name)
			continue
		}
		if ref, ok := entry["$ref"].(string); ok {
			if _, err := resolveLocalRefErr(spec, ref); err != nil {
				add("%s[%q].$ref: %v", path, name, err)
			}
		}
	}
}

func validateResponseReference(spec map[string]any, raw any, path string, add addError) {
	response, ok := raw.(map[string]any)
	if !ok {
		add("%s: response must be an object", path)
		return
	}
	if ref, ok := response["$ref"].(string); ok {
		resolved, err := resolveLocalRefErr(spec, ref)
		if err != nil {
			add("%s.$ref: %v", path, err)
			return
		}
		resolvedMap, ok := resolved.(map[string]any)
		if !ok {
			add("%s.$ref: target is not an object", path)
			return
		}
		validateResponse(spec, resolvedMap, path, add)
		return
	}
	validateResponse(spec, response, path, add)
}

func validateResponse(spec map[string]any, response map[string]any, path string, add addError) {
	if description, ok := response["description"].(string); !ok || description == "" {
		add("%s.description: required non-empty string missing", path)
	}
	rawContent, ok := response["content"]
	if !ok {
		return
	}
	content, ok := rawContent.(map[string]any)
	if !ok {
		add("%s.content: must be an object", path)
		return
	}
	for mediaType, rawMedia := range content {
		media, ok := rawMedia.(map[string]any)
		if !ok {
			add("%s.content[%q]: must be an object", path, mediaType)
			continue
		}
		if rawSchema, ok := media["schema"]; ok {
			schema, ok := rawSchema.(map[string]any)
			if !ok {
				add("%s.content[%q].schema: must be an object", path, mediaType)
			} else {
				validateSchema(spec, schema, path+".content["+mediaType+"].schema", 0, map[string]bool{}, add)
			}
		}
		validateExamples(spec, media, path+".content["+mediaType+"].examples", add)
	}
}

var allowedSchemaTypes = map[string]bool{
	"object": true, "array": true, "string": true, "integer": true,
	"number": true, "boolean": true, "null": true,
}

var allowedSchemaKeys = map[string]bool{
	"type": true, "title": true, "description": true, "required": true,
	"properties": true, "items": true, "additionalProperties": true,
	"enum": true, "format": true, "minLength": true, "maxLength": true,
	"minimum": true, "maximum": true, "pattern": true, "default": true,
	"example": true, "examples": true, "allOf": true, "oneOf": true,
	"anyOf": true, "not": true, "nullable": true, "$ref": true, "$defs": true,
	"definitions": true, "readOnly": true, "writeOnly": true, "deprecated": true,
	"const": true, "uniqueItems": true, "minItems": true, "maxItems": true,
}

func validateSchema(spec map[string]any, schema map[string]any, path string, depth int, visited map[string]bool, add addError) {
	if depth > 64 {
		add("%s: schema nesting too deep", path)
		return
	}
	if ref, ok := schema["$ref"].(string); ok {
		if visited[ref] {
			return
		}
		visited[ref] = true
		target, err := resolveLocalRefErr(spec, ref)
		if err != nil {
			add("%s.$ref: %v", path, err)
			delete(visited, ref)
			return
		}
		targetMap, ok := target.(map[string]any)
		if !ok {
			add("%s.$ref: target is not a schema object", path)
			delete(visited, ref)
			return
		}
		validateSchema(spec, targetMap, path+"->"+ref, depth+1, visited, add)
		delete(visited, ref)
	}
	for key := range schema {
		if !allowedSchemaKeys[key] && !strings.HasPrefix(key, "x-") {
			add("%s: unexpected schema field %q", path, key)
		}
	}
	if rawType, ok := schema["type"]; ok {
		switch typed := rawType.(type) {
		case string:
			if !allowedSchemaTypes[typed] {
				add("%s.type: invalid type %q", path, typed)
			}
		case []any:
			for _, item := range typed {
				name, ok := item.(string)
				if !ok || !allowedSchemaTypes[name] {
					add("%s.type: invalid type entry %v", path, item)
				}
			}
		default:
			add("%s.type: must be a string or array of strings", path)
		}
	}
	var props map[string]any
	if rawProps, ok := schema["properties"]; ok {
		props, ok = rawProps.(map[string]any)
		if !ok {
			add("%s.properties: must be an object", path)
		} else {
			for name, rawProp := range props {
				prop, ok := rawProp.(map[string]any)
				if !ok {
					add("%s.properties[%q]: must be a schema object", path, name)
					continue
				}
				validateSchema(spec, prop, path+".properties."+name, depth+1, visited, add)
			}
		}
	}
	if rawRequired, ok := schema["required"]; ok {
		list, ok := rawRequired.([]any)
		if !ok {
			add("%s.required: must be an array", path)
		} else {
			seen := map[string]bool{}
			for _, item := range list {
				name, ok := item.(string)
				if !ok || name == "" {
					add("%s.required: entries must be non-empty strings", path)
					continue
				}
				if seen[name] {
					add("%s.required: duplicate field %q", path, name)
				}
				seen[name] = true
				if props != nil {
					if _, exists := props[name]; !exists {
						add("%s.required: field %q is not in properties", path, name)
					}
				}
			}
		}
	}
	if rawItems, ok := schema["items"]; ok {
		itemSchema, ok := rawItems.(map[string]any)
		if !ok {
			add("%s.items: must be a schema object", path)
		} else {
			validateSchema(spec, itemSchema, path+".items", depth+1, visited, add)
		}
	}
	if rawAdditional, ok := schema["additionalProperties"]; ok {
		switch typed := rawAdditional.(type) {
		case bool:
		case map[string]any:
			validateSchema(spec, typed, path+".additionalProperties", depth+1, visited, add)
		default:
			add("%s.additionalProperties: must be boolean or schema", path)
		}
	}
	if rawEnum, ok := schema["enum"]; ok {
		list, ok := rawEnum.([]any)
		if !ok || len(list) == 0 {
			add("%s.enum: must be a non-empty array", path)
		}
	}
	if rawPattern, ok := schema["pattern"]; ok {
		pattern, ok := rawPattern.(string)
		if !ok {
			add("%s.pattern: must be a string", path)
		} else if _, err := regexp.Compile(pattern); err != nil {
			add("%s.pattern: invalid regular expression: %v", path, err)
		}
	}
	for _, key := range []string{"allOf", "oneOf", "anyOf"} {
		raw, ok := schema[key]
		if !ok {
			continue
		}
		list, ok := raw.([]any)
		if !ok || len(list) == 0 {
			add("%s.%s: must be a non-empty array", path, key)
			continue
		}
		for index, rawEntry := range list {
			entry, ok := rawEntry.(map[string]any)
			if !ok {
				add("%s.%s[%d]: must be a schema object", path, key, index)
				continue
			}
			validateSchema(spec, entry, fmt.Sprintf("%s.%s[%d]", path, key, index), depth+1, visited, add)
		}
	}
}

func resolveLocalRefErr(spec map[string]any, ref string) (any, error) {
	if !strings.HasPrefix(ref, "#/") {
		return nil, fmt.Errorf("non-local reference %q", ref)
	}
	var current any = spec
	for _, segment := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
		segment = strings.ReplaceAll(strings.ReplaceAll(segment, "~1", "/"), "~0", "~")
		mapping, ok := current.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("reference %q traverses a non-object", ref)
		}
		next, ok := mapping[segment]
		if !ok {
			return nil, fmt.Errorf("reference %q does not resolve at %q", ref, segment)
		}
		current = next
	}
	return current, nil
}

// validateValueAgainstSchema validates a decoded JSON value against our
// documented OpenAPI schema subset. It returns human-readable failures.
func validateValueAgainstSchema(spec map[string]any, schema map[string]any, value any, path string, depth int) []string {
	if depth > 64 {
		return []string{path + ": validation depth exceeded"}
	}
	var failures []string
	if ref, ok := schema["$ref"].(string); ok {
		target, err := resolveLocalRefErr(spec, ref)
		if err != nil {
			return []string{fmt.Sprintf("%s: %v", path, err)}
		}
		targetMap, ok := target.(map[string]any)
		if !ok {
			return []string{fmt.Sprintf("%s: ref %q is not a schema", path, ref)}
		}
		failures = append(failures, validateValueAgainstSchema(spec, targetMap, value, path, depth+1)...)
	}
	if rawEnum, ok := schema["enum"]; ok {
		if list, ok := rawEnum.([]any); ok {
			found := false
			for _, candidate := range list {
				if valuesEqual(candidate, value) {
					found = true
					break
				}
			}
			if !found {
				failures = append(failures, fmt.Sprintf("%s: value %v is not in enum %v", path, value, list))
			}
		}
	}
	if rawAllOf, ok := schema["allOf"]; ok {
		if list, ok := rawAllOf.([]any); ok {
			for index, rawEntry := range list {
				entry, ok := rawEntry.(map[string]any)
				if !ok {
					continue
				}
				failures = append(failures, validateValueAgainstSchema(spec, entry, value, fmt.Sprintf("%s.allOf[%d]", path, index), depth+1)...)
			}
		}
	}
	typeName, _ := schema["type"].(string)
	switch typeName {
	case "object":
		object, ok := value.(map[string]any)
		if !ok {
			failures = append(failures, fmt.Sprintf("%s: expected object, got %T", path, value))
			return failures
		}
		if rawRequired, ok := schema["required"]; ok {
			list, _ := rawRequired.([]any)
			for _, item := range list {
				name, _ := item.(string)
				if _, exists := object[name]; !exists {
					failures = append(failures, fmt.Sprintf("%s: missing required property %q", path, name))
				}
			}
		}
		props, _ := schema["properties"].(map[string]any)
		for name, item := range object {
			if rawProp, ok := props[name]; ok {
				prop, _ := rawProp.(map[string]any)
				if prop != nil {
					failures = append(failures, validateValueAgainstSchema(spec, prop, item, path+"."+name, depth+1)...)
				}
				continue
			}
			switch additional := schema["additionalProperties"].(type) {
			case bool:
				if !additional {
					failures = append(failures, fmt.Sprintf("%s: unexpected property %q", path, name))
				}
			case map[string]any:
				failures = append(failures, validateValueAgainstSchema(spec, additional, item, path+"."+name, depth+1)...)
			}
		}
	case "array":
		list, ok := value.([]any)
		if !ok {
			failures = append(failures, fmt.Sprintf("%s: expected array, got %T", path, value))
			return failures
		}
		if minimum, ok := schema["minItems"].(int); ok && len(list) < minimum {
			failures = append(failures, fmt.Sprintf("%s: array length %d is below minItems %d", path, len(list), minimum))
		}
		if itemSchema, ok := schema["items"].(map[string]any); ok {
			for index, item := range list {
				failures = append(failures, validateValueAgainstSchema(spec, itemSchema, item, fmt.Sprintf("%s[%d]", path, index), depth+1)...)
			}
		}
	case "string":
		text, ok := value.(string)
		if !ok {
			failures = append(failures, fmt.Sprintf("%s: expected string, got %T", path, value))
			return failures
		}
		if format, _ := schema["format"].(string); format != "" {
			switch format {
			case "date":
				if !dateOnlyPattern.MatchString(text) {
					failures = append(failures, fmt.Sprintf("%s: %q is not a date-only value", path, text))
				} else if _, err := time.Parse("2006-01-02", text); err != nil {
					failures = append(failures, fmt.Sprintf("%s: %q is not a valid calendar date", path, text))
				}
			case "date-time":
				if _, err := time.Parse(time.RFC3339, text); err != nil {
					failures = append(failures, fmt.Sprintf("%s: %q is not an RFC 3339 instant", path, text))
				}
			case "email":
				if !strings.Contains(text, "@") || strings.ContainsAny(text, " \t\r\n") {
					failures = append(failures, fmt.Sprintf("%s: %q is not an email address", path, text))
				}
			}
		}
		if minLength, ok := schema["minLength"].(int); ok && len([]rune(text)) < minLength {
			failures = append(failures, fmt.Sprintf("%s: %q is shorter than minLength %d", path, text, minLength))
		}
		if maxLength, ok := schema["maxLength"].(int); ok && len([]rune(text)) > maxLength {
			failures = append(failures, fmt.Sprintf("%s: %q is longer than maxLength %d", path, text, maxLength))
		}
		if pattern, ok := schema["pattern"].(string); ok {
			if matched, err := regexp.MatchString(pattern, text); err == nil && !matched {
				failures = append(failures, fmt.Sprintf("%s: %q does not match pattern %q", path, text, pattern))
			}
		}
	case "integer":
		number, ok := numericValue(value)
		if !ok || math.Trunc(number) != number {
			failures = append(failures, fmt.Sprintf("%s: expected integer, got %v", path, value))
			return failures
		}
		if minimum, ok := numericValue(schema["minimum"]); ok && number < minimum {
			failures = append(failures, fmt.Sprintf("%s: %v is below minimum %v", path, number, minimum))
		}
	case "number":
		number, ok := numericValue(value)
		if !ok {
			failures = append(failures, fmt.Sprintf("%s: expected number, got %v", path, value))
			return failures
		}
		if minimum, ok := numericValue(schema["minimum"]); ok && number < minimum {
			failures = append(failures, fmt.Sprintf("%s: %v is below minimum %v", path, number, minimum))
		}
	case "boolean":
		if _, ok := value.(bool); !ok {
			failures = append(failures, fmt.Sprintf("%s: expected boolean, got %T", path, value))
		}
	case "null":
		if value != nil {
			failures = append(failures, fmt.Sprintf("%s: expected null, got %T", path, value))
		}
	}
	return failures
}

func valuesEqual(expected, actual any) bool {
	if expectedNumber, ok := numericValue(expected); ok {
		if actualNumber, ok := numericValue(actual); ok {
			return expectedNumber == actualNumber
		}
		return false
	}
	return reflect.DeepEqual(expected, actual)
}

func numericValue(value any) (float64, bool) {
	switch typed := value.(type) {
	case int:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case float64:
		return typed, true
	case jsonNumber:
		number, err := typed.Float64()
		return number, err == nil
	default:
		return 0, false
	}
}

type jsonNumber interface {
	Float64() (float64, error)
}
