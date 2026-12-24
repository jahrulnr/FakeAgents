package dialect

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
)

// Type is a set of accepted JSON types.
type Type int

// JSON types.
const (
	String Type = 1 << iota
	Integer
	Number
	Bool
	Array
	Object
)

// Field is one documented request field.
type Field struct {
	Name     string
	Type     Type
	Required bool
	Nullable bool
	Enum     []string
	// Min and Max bound a number, the length of a string, or the size of an
	// array. A zero Max means unbounded. Use Check when Type has several bits.
	Min, Max float64
	// Check runs last and returns a message for an invalid value.
	Check func(value any) string
}

// Schema is a request body.
type Schema struct {
	Fields []Field
	// Closed means the provider documents that unlisted fields are rejected
	// (additionalProperties: false).
	Closed bool
}

// Unlisted-field policies.
const (
	UnknownDocumented = "documented"
	UnknownReject     = "reject"
	UnknownIgnore     = "ignore"
)

// Problem codes set by Validate.
const (
	CodeMissing = "missing_required_parameter"
	CodeType    = "invalid_type"
	CodeValue   = "invalid_parameter_value"
	CodeUnknown = "unrecognized_keys"
)

// Validate checks body and returns the unlisted fields it let through.
func (s *Schema) Validate(body map[string]any, policy string) ([]string, *Problem) {
	var ignored []string
	for name := range body {
		if !slices.ContainsFunc(s.Fields, func(field Field) bool { return field.Name == name }) {
			ignored = append(ignored, name)
		}
	}
	slices.Sort(ignored)
	reject := s.Closed && policy != UnknownIgnore || policy == UnknownReject
	if reject && len(ignored) > 0 {
		return nil, &Problem{Param: ignored[0], Code: CodeUnknown,
			Message: "Unrecognized key(s) in object: '" + strings.Join(ignored, "', '") + "'"}
	}
	for _, field := range s.Fields {
		value, present := body[field.Name]
		if !present || value == nil {
			if field.Required {
				return nil, &Problem{Param: field.Name, Code: CodeMissing, Message: field.Name + " is required"}
			}
			if present && !field.Nullable {
				return nil, &Problem{Param: field.Name, Code: CodeType, Message: field.Name + " must not be null"}
			}
			continue
		}
		if !field.accepts(value) {
			return nil, &Problem{Param: field.Name, Code: CodeType, Message: field.wrongType()}
		}
		if message := field.check(value); message != "" {
			return nil, &Problem{Param: field.Name, Code: CodeValue, Message: message}
		}
	}
	return ignored, nil
}

func (f Field) accepts(value any) bool {
	switch typed := value.(type) {
	case string:
		return f.Type&String != 0
	case float64:
		return f.Type&Number != 0 || f.Type&Integer != 0 && typed == math.Trunc(typed)
	case bool:
		return f.Type&Bool != 0
	case []any:
		return f.Type&Array != 0
	default:
		return f.Type&Object != 0
	}
}

func (f Field) check(value any) string {
	switch typed := value.(type) {
	case string:
		if len(f.Enum) > 0 && !slices.Contains(f.Enum, typed) {
			return f.Name + " must be one of " + strings.Join(f.Enum, ", ")
		}
		if f.Required && strings.TrimSpace(typed) == "" {
			return f.Name + " must not be empty"
		}
		if message := f.bounds(float64(len([]rune(typed))), " characters"); message != "" {
			return message
		}
	case float64:
		if message := f.bounds(typed, ""); message != "" {
			return message
		}
	case []any:
		if message := f.bounds(float64(len(typed)), " items"); message != "" {
			return message
		}
	}
	if f.Check != nil {
		return f.Check(value)
	}
	return ""
}

func (f Field) bounds(size float64, unit string) string {
	switch {
	case size >= f.Min && (f.Max == 0 || size <= f.Max):
		return ""
	case f.Max == 0:
		return fmt.Sprintf("%s must be at least %v%s", f.Name, f.Min, unit)
	default:
		return fmt.Sprintf("%s must be between %v and %v%s", f.Name, f.Min, f.Max, unit)
	}
}

func (f Field) wrongType() string {
	var names []string
	for _, entry := range []struct {
		bit  Type
		name string
	}{{String, "string"}, {Integer, "integer"}, {Number, "number"}, {Bool, "boolean"}, {Array, "array"}, {Object, "object"}} {
		if f.Type&entry.bit != 0 {
			names = append(names, entry.name)
		}
	}
	return f.Name + " must be of type " + strings.Join(names, " or ")
}

// FormValue converts a multipart text field to the JSON type the schema lists.
// Text that does not convert is returned as is, so validation reports it.
func (s *Schema) FormValue(name, text string) any {
	for _, field := range s.Fields {
		if field.Name != name || field.Type&String != 0 {
			continue
		}
		if field.Type&(Integer|Number) != 0 {
			if number, err := strconv.ParseFloat(text, 64); err == nil {
				return number
			}
		}
		if field.Type&Bool != 0 {
			if flag, err := strconv.ParseBool(text); err == nil {
				return flag
			}
		}
	}
	return text
}

func str(name string) Field     { return Field{Name: name, Type: String} }
func integer(name string) Field { return Field{Name: name, Type: Integer} }
func boolean(name string) Field { return Field{Name: name, Type: Bool} }
func array(name string) Field   { return Field{Name: name, Type: Array} }

func required(field Field) Field {
	field.Required = true
	return field
}

func nullable(field Field) Field {
	field.Nullable = true
	return field
}

func enum(name string, values ...string) Field {
	return Field{Name: name, Type: String, Enum: values}
}

func between(name string, typ Type, low, high float64) Field {
	return Field{Name: name, Type: typ, Min: low, Max: high}
}

func strs(names ...string) []Field {
	fields := make([]Field, len(names))
	for i, name := range names {
		fields[i] = str(name)
	}
	return fields
}

func text(body map[string]any, name, fallback string) string {
	if value, ok := body[name].(string); ok && value != "" {
		return value
	}
	return fallback
}

func number(body map[string]any, name string, fallback int) int {
	if value, ok := body[name].(float64); ok {
		return int(value)
	}
	return fallback
}

// parsePixels reads WIDTHxHEIGHT (or WIDTH*HEIGHT, which NanoGPT also lists).
func parsePixels(size string) (int, int, bool) {
	w, h, ok := strings.Cut(strings.ReplaceAll(size, "*", "x"), "x")
	if !ok {
		return 0, 0, false
	}
	width, errW := strconv.Atoi(w)
	height, errH := strconv.Atoi(h)
	return width, height, errW == nil && errH == nil && width > 0 && height > 0
}

// maxEdge keeps simulated images small enough to encode quickly.
const maxEdge = 4096

func checkPixels(name string) func(any) string {
	return func(value any) string {
		size, _ := value.(string)
		width, height, ok := parsePixels(size)
		if !ok || width > maxEdge || height > maxEdge {
			return name + " must be WIDTHxHEIGHT"
		}
		return ""
	}
}

var tiers = map[string]int{
	"512": 512, "0.5k": 512, "1k": 1024, "1.5k": 1536, "2k": 2048, "3k": 3072, "4k": 4096,
}

// frame turns a resolution tier and an aspect ratio into pixels. Unknown
// values fall back to a 1K square.
func frame(tier, ratio string) (int, int) {
	edge, ok := tiers[strings.ToLower(tier)]
	if !ok {
		edge = 1024
	}
	w, h, found := strings.Cut(ratio, ":")
	width, errW := strconv.ParseFloat(w, 64)
	height, errH := strconv.ParseFloat(h, 64)
	if !found || errW != nil || errH != nil || width <= 0 || height <= 0 {
		return edge, edge
	}
	if width >= height {
		return edge, max(1, int(math.Round(float64(edge)*height/width)))
	}
	return max(1, int(math.Round(float64(edge)*width/height))), edge
}

func checkRatio(name string) func(any) string {
	return func(value any) string {
		ratio, _ := value.(string)
		w, h, found := strings.Cut(ratio, ":")
		_, errW := strconv.ParseFloat(w, 64)
		_, errH := strconv.ParseFloat(h, 64)
		if ratio != "auto" && (!found || errW != nil || errH != nil) {
			return name + " must be a ratio such as 16:9"
		}
		return ""
	}
}

func pixelText(width, height int) string {
	return strconv.Itoa(width) + "x" + strconv.Itoa(height)
}
