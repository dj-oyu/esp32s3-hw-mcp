package main

import (
	"context"
	"embed"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"runtime/debug"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const version = "0.4.0"

type object map[string]any

//go:embed data/* go_reference.json
var embedded embed.FS

type service struct {
	mu                                 sync.Mutex
	meta                               object
	registers, instructions, pipelines []object
	costSource                         object
	tools                              []*mcp.Tool
	resources                          []*mcp.Resource
}

func (s *service) load() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.meta != nil {
		return nil
	}
	var meta object
	var registers, instructions, pipelines []object
	var costs object
	err := readEmbedded("go_reference.json", &meta)
	for _, file := range []struct {
		name   string
		target any
	}{
		{"data/registers.json", &registers}, {"data/pie_instructions.json", &instructions},
		{"data/pie_pipeline.json", &pipelines}, {"data/pie_measured_costs.json", &costs},
	} {
		if err == nil {
			err = readEmbedded(file.name, file.target)
		}
	}
	if err != nil {
		return err
	}
	s.meta, s.registers, s.instructions, s.pipelines, s.costSource = meta, registers, instructions, pipelines, costs
	return nil
}

func (s *service) release() {
	s.mu.Lock()
	s.meta, s.registers, s.instructions, s.pipelines, s.costSource = nil, nil, nil, nil, nil
	s.mu.Unlock()
	debug.FreeOSMemory()
}

func readEmbedded(name string, value any) error {
	body, err := embedded.ReadFile(name)
	if err != nil {
		return err
	}
	return json.Unmarshal(body, value)
}

func newService() (*service, error) {
	s := &service{}
	if err := s.load(); err != nil {
		return nil, err
	}
	for _, schema := range []struct {
		key    string
		target any
	}{{"tools", &s.tools}, {"resources", &s.resources}} {
		b, err := json.Marshal(s.meta[schema.key])
		if err != nil {
			return nil, err
		}
		if err = json.Unmarshal(b, schema.target); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func obj(v any) object {
	switch value := v.(type) {
	case object:
		return value
	case map[string]any:
		return value
	default:
		return nil
	}
}
func str(o object, k string) string { v, _ := o[k].(string); return v }
func num(o object, k string, fallback int) int {
	if v, ok := o[k].(float64); ok {
		return int(v)
	}
	if v, ok := o[k].(int); ok {
		return v
	}
	return fallback
}
func decimal(o object, k string) float64 { v, _ := o[k].(float64); return v }
func yes(o object, k string, fallback bool) bool {
	if v, ok := o[k].(bool); ok {
		return v
	}
	return fallback
}
func vals(o object, k string) []any { v, _ := o[k].([]any); return v }
func rows(o object, k string) []object {
	out := []object{}
	for _, v := range vals(o, k) {
		if r := obj(v); r != nil {
			out = append(out, r)
		}
	}
	return out
}
func stringsOf(o object, k string) []string {
	out := []string{}
	for _, x := range vals(o, k) {
		if v, ok := x.(string); ok {
			out = append(out, v)
		}
	}
	return out
}
func selectKeys(o object, keys ...string) object {
	out := object{}
	for _, k := range keys {
		out[k] = o[k]
	}
	return out
}
func clone(o object) object {
	out := object{}
	for k, v := range o {
		out[k] = v
	}
	return out
}
func query(o object, k string) string   { return strings.ToUpper(strings.TrimSpace(str(o, k))) }
func containsUpper(text, q string) bool { return strings.Contains(strings.ToUpper(text), q) }

func (s *service) cite(page int, what string) object {
	d := obj(obj(s.meta["docs"])["trm"])
	out := selectKeys(d, "document", "version", "url")
	out["page"], out["what"], out["doc_sha256"] = page, what, d["sha256"]
	return out
}

func (s *service) call(ctx context.Context, name string, a object) object {
	switch name {
	case "get_instruction", "get_register", "list_registers", "list_peripherals":
		return s.lookup(name, a)
	case "search_manual", "get_page":
		return s.corpus(ctx, name, a)
	case "instruction_pipeline", "analyze_sequence":
		return s.pipelineTool(name, a)
	case "toolchain_status", "check_asm", "decode_instruction", "instruction_encoding":
		return s.assemblerTool(ctx, name, a)
	case "measured_timing", "example_measured_semantics", "manual_errata", "measured_costs", "pie_cost_estimate":
		return s.measurement(name, a)
	case "knowledge_routes":
		return s.registry(ctx, yes(a, "include_counts", true))
	default:
		return object{"error": "unknown_tool"}
	}
}

func (s *service) resource(ctx context.Context, uri string) ([]byte, error) {
	switch uri {
	case "esp32s3://registry":
		return json.Marshal(s.registry(ctx, true))
	case "esp32s3://docs/sources":
		return []byte(str(s.meta, "sources")), nil
	case "esp32s3://pocketjs/pie-costs":
		return embedded.ReadFile("data/pie_measured_costs.json")
	case "esp32s3://trm/pie-hazards":
		return embedded.ReadFile("data/pie_hazards.md")
	case "esp32s3://trm/review":
		return embedded.ReadFile("data/pie_review.json")
	}
	return nil, mcp.ResourceNotFoundError(uri)
}

func (s *service) server(idle *idleReclaimer) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: "esp32s3-hw", Version: version}, &mcp.ServerOptions{
		Instructions: "ESP32-S3 PIE, registers, assembler verification, and hardware data. Preserve the citation and measurement provenance when quoting results.",
	})
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method == "tools/call" || method == "resources/read" {
				idle.begin()
				defer idle.end()
				if err := s.load(); err != nil {
					return nil, err
				}
			}
			return next(ctx, method, req)
		}
	})
	for _, tool := range s.tools {
		mcp.AddTool(server, tool, func(ctx context.Context, r *mcp.CallToolRequest, a object) (*mcp.CallToolResult, object, error) {
			return nil, s.call(ctx, r.Params.Name, a), nil
		})
	}
	for _, r := range s.resources {
		server.AddResource(r, func(ctx context.Context, _ *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			body, err := s.resource(ctx, r.URI)
			if err != nil {
				return nil, err
			}
			return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: r.URI, MIMEType: r.MIMEType, Text: string(body)}}}, nil
		})
	}
	return server
}

func main() {
	list := flag.Bool("list", false, "List MCP tools")
	registry := flag.Bool("registry", false, "Show knowledge routes as JSON")
	paths := flag.Bool("paths", false, "Show knowledge and toolchain paths")
	showVersion := flag.Bool("version", false, "Show server version")
	flag.Parse()
	if os.Getenv("ESP32S3_DATA_DIR") != "" {
		fmt.Fprintln(os.Stderr, "Use the Python entry point for ESP32S3_DATA_DIR overrides; the Go binary ships its reference data.")
		os.Exit(2)
	}
	ctx := context.Background()
	s, err := newService()
	if err == nil {
		switch {
		case *list:
			for _, tool := range s.tools {
				fmt.Printf("- %s: %s\n", tool.Name, tool.Description)
			}
		case *showVersion:
			fmt.Println("esp32s3-hw-mcp", version)
		case *paths:
			err = json.NewEncoder(os.Stdout).Encode(object{"roots": roots(), "toolchain": assemblerStatus(ctx)})
		case *registry:
			err = json.NewEncoder(os.Stdout).Encode(s.registry(ctx, true))
		default:
			delay, e := idleAfter()
			if e != nil {
				err = e
				break
			}
			idle := newIdleReclaimer(delay, s.release)
			err = s.server(idle).Run(ctx, &mcp.StdioTransport{})
			idle.close()
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
