package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

type OpenAPI struct {
	OpenAPI    string                 `json:"openapi"`
	Info       map[string]interface{} `json:"info"`
	Paths      map[string]PathItem    `json:"paths"`
	Components Components             `json:"components"`
}

type PathItem struct {
	Get        *Operation `json:"get,omitempty"`
	Post       *Operation `json:"post,omitempty"`
	Put        *Operation `json:"put,omitempty"`
	Delete     *Operation `json:"delete,omitempty"`
	Patch      *Operation `json:"patch,omitempty"`
	Options    *Operation `json:"options,omitempty"`
	Head       *Operation `json:"head,omitempty"`
	Parameters []Param    `json:"parameters,omitempty"`
}

type Operation struct {
	Tags        []string               `json:"tags,omitempty"`
	Summary     string                 `json:"summary,omitempty"`
	Description string                 `json:"description,omitempty"`
	OperationID string                 `json:"operationId,omitempty"`
	Parameters  []Param                `json:"parameters,omitempty"`
	RequestBody *RequestBody           `json:"requestBody,omitempty"`
	Responses   map[string]Response    `json:"responses"`
	Deprecated  bool                   `json:"deprecated,omitempty"`
}

type Param struct {
	Name        string      `json:"name"`
	In          string      `json:"in"`
	Description string      `json:"description,omitempty"`
	Required    bool        `json:"required,omitempty"`
	Schema      *Schema     `json:"schema,omitempty"`
	Example     interface{} `json:"example,omitempty"`
}

type RequestBody struct {
	Description string                `json:"description,omitempty"`
	Content     map[string]MediaType  `json:"content"`
	Required    bool                  `json:"required,omitempty"`
}

type MediaType struct {
	Schema   *Schema     `json:"schema,omitempty"`
	Example  interface{} `json:"example,omitempty"`
	Examples interface{} `json:"examples,omitempty"`
}

type Response struct {
	Description string               `json:"description"`
	Content     map[string]MediaType `json:"content,omitempty"`
}

type Components struct {
	Schemas         map[string]Schema         `json:"schemas,omitempty"`
	Parameters      map[string]Param          `json:"parameters,omitempty"`
	RequestBodies   map[string]RequestBody    `json:"requestBodies,omitempty"`
	Responses       map[string]Response       `json:"responses,omitempty"`
}

type Schema struct {
	Type                 string                 `json:"type,omitempty"`
	Format               string                 `json:"format,omitempty"`
	Properties           map[string]Schema      `json:"properties,omitempty"`
	Items                *Schema                `json:"items,omitempty"`
	Required             []string               `json:"required,omitempty"`
	Ref                  string                 `json:"$ref,omitempty"`
	Example              interface{}            `json:"example,omitempty"`
	Enum                 []interface{}          `json:"enum,omitempty"`
	MinLength            *int                   `json:"minLength,omitempty"`
	MaxLength            *int                   `json:"maxLength,omitempty"`
	Minimum              *int                   `json:"minimum,omitempty"`
	Maximum              *int                   `json:"maximum,omitempty"`
	MinItems             *int                   `json:"minItems,omitempty"`
	MaxItems             *int                   `json:"maxItems,omitempty"`
	AdditionalProperties *Schema                `json:"additionalProperties,omitempty"`
	AllOf                []Schema               `json:"allOf,omitempty"`
	AnyOf                []Schema               `json:"anyOf,omitempty"`
	OneOf                []Schema               `json:"oneOf,omitempty"`
}

type Route struct {
	Pattern    *regexp.Regexp
	PathParams []string
	Method     string
	Operation  *Operation
	PathItem   *PathItem
}

var (
	specPath  string
	port      string
	delay     time.Duration
	apiSpec   *OpenAPI
	routes    []Route
	specMutex sync.RWMutex
	lastHash  string
)

func main() {
	flag.StringVar(&specPath, "spec", "openapi.json", "Path to OpenAPI specification file")
	flag.StringVar(&port, "port", "8080", "Server port")
	var delayStr string
	flag.StringVar(&delayStr, "delay", "0ms", "Response delay (e.g., 200ms, 1s)")
	flag.Parse()

	var err error
	delay, err = time.ParseDuration(delayStr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Invalid delay format: %v\n", err)
		os.Exit(1)
	}

	if err := loadSpec(); err != nil {
		fmt.Fprintf(os.Stderr, "Failed to load spec: %v\n", err)
		os.Exit(1)
	}

	go watchSpec()

	mux := http.NewServeMux()
	mux.HandleFunc("/", handleRequest)

	addr := ":" + port
	fmt.Printf("OpenAPI Mock Server running on http://localhost%s\n", addr)
	fmt.Printf("Spec: %s\n", specPath)
	fmt.Printf("Delay: %v\n", delay)
	if err := http.ListenAndServe(addr, mux); err != nil {
		fmt.Fprintf(os.Stderr, "Server error: %v\n", err)
		os.Exit(1)
	}
}

func loadSpec() error {
	data, err := os.ReadFile(specPath)
	if err != nil {
		return fmt.Errorf("read spec file: %w", err)
	}

	var spec OpenAPI
	if err := json.Unmarshal(data, &spec); err != nil {
		return fmt.Errorf("parse spec: %w", err)
	}

	if spec.Paths == nil {
		return fmt.Errorf("no paths found in spec")
	}

	newRoutes := make([]Route, 0, len(spec.Paths)*7)
	for path, pathItem := range spec.Paths {
		pattern, pathParams := convertPath(path)

		methods := map[string]*Operation{
			"GET":     pathItem.Get,
			"POST":    pathItem.Post,
			"PUT":     pathItem.Put,
			"DELETE":  pathItem.Delete,
			"PATCH":   pathItem.Patch,
			"OPTIONS": pathItem.Options,
			"HEAD":    pathItem.Head,
		}

		for method, op := range methods {
			if op == nil {
				continue
			}
			piCopy := pathItem
			newRoutes = append(newRoutes, Route{
				Pattern:    regexp.MustCompile("^" + pattern + "$"),
				PathParams: pathParams,
				Method:     method,
				Operation:  op,
				PathItem:   &piCopy,
			})
		}
	}

	specMutex.Lock()
	apiSpec = &spec
	routes = newRoutes
	specMutex.Unlock()

	lastHash = hashData(data)
	fmt.Println("Specification loaded successfully")
	printRoutes()
	return nil
}

func hashData(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

func watchSpec() {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	for range ticker.C {
		data, err := os.ReadFile(specPath)
		if err != nil {
			continue
		}
		currentHash := hashData(data)
		if currentHash != lastHash {
			fmt.Println("\nDetected spec change, reloading...")
			if err := loadSpec(); err != nil {
				fmt.Fprintf(os.Stderr, "Failed to reload spec: %v\n", err)
			} else {
				lastHash = currentHash
			}
		}
	}
}



func convertPath(path string) (string, []string) {
	var params []string
	parts := strings.Split(path, "/")
	for i, part := range parts {
		if strings.HasPrefix(part, "{") && strings.HasSuffix(part, "}") {
			paramName := part[1 : len(part)-1]
			params = append(params, paramName)
			parts[i] = "([^/]+)"
		} else {
			parts[i] = regexp.QuoteMeta(part)
		}
	}
	return strings.Join(parts, "/"), params
}

func printRoutes() {
	fmt.Println("Registered routes:")
	for _, r := range routes {
		fmt.Printf("  %-7s %s\n", r.Method, r.Pattern.String())
	}
}

func handleRequest(w http.ResponseWriter, r *http.Request) {
	if delay > 0 {
		time.Sleep(delay)
	}

	specMutex.RLock()
	defer specMutex.RUnlock()

	route, pathValues := matchRoute(r)
	if route == nil {
		http.Error(w, "Not Found", http.StatusNotFound)
		return
	}

	if !validateRequest(w, r, route, pathValues) {
		return
	}

	statusCode, mediaType := selectResponse(route.Operation)
	if mediaType == nil {
		http.Error(w, "No response defined", http.StatusInternalServerError)
		return
	}

	var responseData interface{}
	if mediaType.Example != nil {
		responseData = mediaType.Example
	} else if mediaType.Schema != nil {
		responseData = generateMockFromSchema(mediaType.Schema)
	} else {
		responseData = map[string]string{"message": "ok"}
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(statusCode)
	json.NewEncoder(w).Encode(responseData)
}

func matchRoute(r *http.Request) (*Route, map[string]string) {
	for _, route := range routes {
		if route.Method != r.Method {
			continue
		}
		matches := route.Pattern.FindStringSubmatch(r.URL.Path)
		if matches == nil {
			continue
		}
		pathValues := make(map[string]string)
		for i, name := range route.PathParams {
			if i+1 < len(matches) {
				pathValues[name] = matches[i+1]
			}
		}
		return &route, pathValues
	}
	return nil, nil
}

func validateRequest(w http.ResponseWriter, r *http.Request, route *Route, pathValues map[string]string) bool {
	params := append(route.PathItem.Parameters, route.Operation.Parameters...)

	for _, p := range params {
		var value string
		switch p.In {
		case "path":
			value = pathValues[p.Name]
		case "query":
			value = r.URL.Query().Get(p.Name)
		case "header":
			value = r.Header.Get(p.Name)
		}

		if p.Required && value == "" {
			http.Error(w, fmt.Sprintf("Missing required %s parameter: %s", p.In, p.Name), http.StatusBadRequest)
			return false
		}

		if value != "" && p.Schema != nil {
			if !validateValue(value, p.Schema) {
				http.Error(w, fmt.Sprintf("Invalid %s parameter: %s", p.In, p.Name), http.StatusBadRequest)
				return false
			}
		}
	}

	if route.Operation.RequestBody != nil {
		rb := route.Operation.RequestBody
		mt, ok := rb.Content["application/json"]
		if ok && mt.Schema != nil {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, "Failed to read request body", http.StatusBadRequest)
				return false
			}
			r.Body = io.NopCloser(strings.NewReader(string(body)))

			if len(body) == 0 {
				if rb.Required {
					http.Error(w, "Request body is required", http.StatusBadRequest)
					return false
				}
			} else {
				var data interface{}
				if err := json.Unmarshal(body, &data); err != nil {
					http.Error(w, "Invalid JSON body", http.StatusBadRequest)
					return false
				}
				if !validateJSON(data, mt.Schema) {
					http.Error(w, "Request body does not match schema", http.StatusBadRequest)
					return false
				}
			}
		}
	}

	return true
}

func validateValue(value string, schema *Schema) bool {
	s := resolveSchema(schema)
	switch s.Type {
	case "integer":
		_, err := strconv.Atoi(value)
		return err == nil
	case "number":
		_, err := strconv.ParseFloat(value, 64)
		return err == nil
	case "boolean":
		_, err := strconv.ParseBool(value)
		return err == nil
	case "string":
		if s.Enum != nil {
			for _, e := range s.Enum {
				if fmt.Sprintf("%v", e) == value {
					return true
				}
			}
			return false
		}
		return true
	}
	return true
}

func validateJSON(data interface{}, schema *Schema) bool {
	s := resolveSchema(schema)
	if s.Example != nil {
		return true
	}

	switch s.Type {
	case "object":
		obj, ok := data.(map[string]interface{})
		if !ok {
			return false
		}
		for _, req := range s.Required {
			if _, exists := obj[req]; !exists {
				return false
			}
		}
		for key, propSchema := range s.Properties {
			if val, exists := obj[key]; exists {
				if !validateJSON(val, &propSchema) {
					return false
				}
			}
		}
		return true
	case "array":
		arr, ok := data.([]interface{})
		if !ok {
			return false
		}
		if s.Items != nil {
			for _, item := range arr {
				if !validateJSON(item, s.Items) {
					return false
				}
			}
		}
		return true
	case "string":
		_, ok := data.(string)
		if ok && s.Enum != nil {
			strVal := data.(string)
			for _, e := range s.Enum {
				if fmt.Sprintf("%v", e) == strVal {
					return true
				}
			}
			return false
		}
		return ok
	case "integer":
		switch data.(type) {
		case float64:
			return data.(float64) == float64(int(data.(float64)))
		case int, int64:
			return true
		default:
			return false
		}
	case "number":
		switch data.(type) {
		case float64, int, int64:
			return true
		default:
			return false
		}
	case "boolean":
		_, ok := data.(bool)
		return ok
	}
	return true
}

func selectResponse(op *Operation) (int, *MediaType) {
	if resp, ok := op.Responses["200"]; ok {
		if mt, ok := resp.Content["application/json"]; ok {
			return http.StatusOK, &mt
		}
	}

	for code, resp := range op.Responses {
		if len(code) == 3 && code[0] == '2' {
			if mt, ok := resp.Content["application/json"]; ok {
				codeInt, _ := strconv.Atoi(code)
				return codeInt, &mt
			}
		}
	}

	return http.StatusOK, nil
}

func generateMockFromSchema(schema *Schema) interface{} {
	return generateMockFromSchemaDepth(schema, 0)
}

func generateMockFromSchemaDepth(schema *Schema, depth int) interface{} {
	if depth > 10 {
		return nil
	}
	s := resolveSchema(schema)

	if s.Example != nil {
		return s.Example
	}

	if s.Enum != nil && len(s.Enum) > 0 {
		return s.Enum[rand.Intn(len(s.Enum))]
	}

	if len(s.AnyOf) > 0 {
		return generateMockFromSchemaDepth(&s.AnyOf[rand.Intn(len(s.AnyOf))], depth+1)
	}
	if len(s.OneOf) > 0 {
		return generateMockFromSchemaDepth(&s.OneOf[rand.Intn(len(s.OneOf))], depth+1)
	}
	if len(s.AllOf) > 0 {
		result := make(map[string]interface{})
		for _, sub := range s.AllOf {
			resolved := resolveSchema(&sub)
			if resolved.Type == "object" {
				for k, v := range generateMockFromSchemaDepth(&sub, depth+1).(map[string]interface{}) {
					result[k] = v
				}
			}
		}
		return result
	}

	switch s.Type {
	case "object":
		return generateObjectDepth(s, depth+1)
	case "array":
		return generateArrayDepth(s, depth+1)
	case "string":
		return generateString(s)
	case "integer":
		return generateInteger(s)
	case "number":
		return generateNumber(s)
	case "boolean":
		return rand.Intn(2) == 1
	default:
		return generateObjectDepth(s, depth+1)
	}
}

func resolveSchema(s *Schema) *Schema {
	if s == nil {
		return &Schema{Type: "object"}
	}
	if s.Ref == "" {
		return s
	}
	parts := strings.Split(s.Ref, "/")
	name := parts[len(parts)-1]
	if apiSpec != nil && apiSpec.Components.Schemas != nil {
		if resolved, ok := apiSpec.Components.Schemas[name]; ok {
			return &resolved
		}
	}
	return s
}

func generateObject(s *Schema) map[string]interface{} {
	return generateObjectDepth(s, 0)
}

func generateObjectDepth(s *Schema, depth int) map[string]interface{} {
	result := make(map[string]interface{})
	if s.Properties == nil {
		return result
	}
	for name, prop := range s.Properties {
		propCopy := prop
		result[name] = generateMockFromSchemaDepth(&propCopy, depth)
	}
	if s.AdditionalProperties != nil {
		extraCount := rand.Intn(2)
		for i := 0; i < extraCount; i++ {
			key := fmt.Sprintf("extraField%d", i)
			result[key] = generateMockFromSchemaDepth(s.AdditionalProperties, depth)
		}
	}
	return result
}

func generateArray(s *Schema) []interface{} {
	return generateArrayDepth(s, 0)
}

func generateArrayDepth(s *Schema, depth int) []interface{} {
	minItems := 1
	maxItems := 3
	if s.MinItems != nil {
		minItems = *s.MinItems
	}
	if s.MaxItems != nil {
		maxItems = *s.MaxItems
	}
	if maxItems < minItems {
		maxItems = minItems
	}
	count := minItems
	if maxItems > minItems {
		count = minItems + rand.Intn(maxItems-minItems+1)
	}
	result := make([]interface{}, count)
	for i := 0; i < count; i++ {
		if s.Items != nil {
			result[i] = generateMockFromSchemaDepth(s.Items, depth)
		} else {
			result[i] = generateRandomValue()
		}
	}
	return result
}

func generateString(s *Schema) string {
	minLen := 5
	maxLen := 15
	if s.MinLength != nil {
		minLen = *s.MinLength
	}
	if s.MaxLength != nil {
		maxLen = *s.MaxLength
	}
	if maxLen < minLen {
		maxLen = minLen
	}
	length := minLen
	if maxLen > minLen {
		length = minLen + rand.Intn(maxLen-minLen+1)
	}

	switch s.Format {
	case "email":
		return fmt.Sprintf("user%d@example.com", rand.Intn(1000))
	case "uuid":
		return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
			rand.Intn(0x100000000), rand.Intn(0x10000),
			0x4000+rand.Intn(0x1000),
			0x8000+rand.Intn(0x4000),
			rand.Intn(0x1000000000000))
	case "date-time":
		return time.Now().UTC().Format(time.RFC3339)
	case "date":
		return time.Now().UTC().Format("2006-01-02")
	case "uri":
		return fmt.Sprintf("https://example.com/resource/%d", rand.Intn(1000))
	default:
		return randomString(length)
	}
}

func generateInteger(s *Schema) int {
	minVal := 0
	maxVal := 100
	if s.Minimum != nil {
		minVal = *s.Minimum
	}
	if s.Maximum != nil {
		maxVal = *s.Maximum
	}
	if maxVal <= minVal {
		return minVal
	}
	return minVal + rand.Intn(maxVal-minVal+1)
}

func generateNumber(s *Schema) float64 {
	minVal := 0.0
	maxVal := 100.0
	if s.Minimum != nil {
		minVal = float64(*s.Minimum)
	}
	if s.Maximum != nil {
		maxVal = float64(*s.Maximum)
	}
	return minVal + rand.Float64()*(maxVal-minVal)
}

func randomString(length int) string {
	const chars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	b := make([]byte, length)
	for i := range b {
		b[i] = chars[rand.Intn(len(chars))]
	}
	return string(b)
}

func generateRandomValue() interface{} {
	switch rand.Intn(4) {
	case 0:
		return randomString(8)
	case 1:
		return rand.Intn(100)
	case 2:
		return rand.Float64() * 100
	case 3:
		return rand.Intn(2) == 1
	}
	return randomString(8)
}
