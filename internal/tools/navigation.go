// Package tools provides MCP tools for navigating Godot documentation.
package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/alvarosdev/godot-docs-mcp/internal/docs"
	"github.com/alvarosdev/godot-docs-mcp/internal/search"
)

// RegisterTools registers all navigation tools on the MCP server.
func RegisterTools(srv *mcp.Server, store docs.DocStoreReader, meta *docs.VersionMetadata, docsRoot string, searcher *search.Searcher) {
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "get_available_versions",
		Description: "Get the list of available Godot documentation versions and metadata. Returns a JSON string with versions, latest version, and build date. Use this tool first to discover which Godot versions are available.",
	}, makeGetAvailableVersions(meta))

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "get_documentation_tree",
		Description: "Get a tree-style overview of the documentation folder for a specific version.",
	}, makeGetDocumentationTree(meta, store))

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "get_documentation_file",
		Description: "Get the content of a specific documentation file for a given version.",
	}, makeGetDocumentationFile(meta, store, docsRoot))

	if searcher != nil {
		mcp.AddTool(srv, &mcp.Tool{
			Name:        "search_documentation",
			Description: "Search Godot documentation by keyword or phrase. Returns ranked results with file paths, scores, and text snippets showing matching content. Use this when you don't know the exact file path.",
		}, makeSearchDocumentation(searcher))
	}

	mcp.AddTool(srv, &mcp.Tool{
		Name:        "get_class_overview",
		Description: "Get structured metadata for a Godot class: inheritance, summary, member counts, and member lists (methods, properties, signals). Returns JSON.",
	}, makeGetClassOverview(store, meta))
}

// makeGetAvailableVersions returns the handler for get_available_versions.
func makeGetAvailableVersions(meta *docs.VersionMetadata) mcp.ToolHandlerFor[struct{}, struct{}] {
	return func(ctx context.Context, req *mcp.CallToolRequest, args struct{}) (*mcp.CallToolResult, struct{}, error) {
		if meta == nil {
			return errorResult("No version metadata available. Documentation may not be loaded."), struct{}{}, nil
		}
		data, err := json.MarshalIndent(meta, "", "  ")
		if err != nil {
			return errorResult(fmt.Sprintf("Error encoding version metadata: %v", err)), struct{}{}, nil
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: string(data)}},
		}, struct{}{}, nil
	}
}

type getDocTreeArgs struct {
	Version string `json:"version,omitempty" jsonschema:"Godot version string (e.g. '4.8', '3.6'). If omitted, defaults to the latest available version."`
}

// makeGetDocumentationTree returns the handler for get_documentation_tree.
func makeGetDocumentationTree(meta *docs.VersionMetadata, store docs.DocStoreReader) mcp.ToolHandlerFor[getDocTreeArgs, struct{}] {
	return func(ctx context.Context, req *mcp.CallToolRequest, args getDocTreeArgs) (*mcp.CallToolResult, struct{}, error) {
		version := args.Version
		if version == "" {
			if meta == nil {
				return errorResult("No version metadata available and no version specified."), struct{}{}, nil
			}
			version = meta.Latest
		}

		treePath := version + "/docs_tree.txt"
		content, ok := store.Get(treePath)
		if !ok {
			return errorResult(fmt.Sprintf(
				"Documentation tree not found for version %s. Use get_available_versions() to see available versions.", version)), struct{}{}, nil
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: content}},
		}, struct{}{}, nil
	}
}

type getDocFileArgs struct {
	FilePath string `json:"file_path" jsonschema:"Path to the documentation file relative to the version docs directory (e.g. 'classes/class_camera2d.md'). Fallback to .rst is available for files that failed GFM conversion."`
	Version  string `json:"version,omitempty" jsonschema:"Godot version string (e.g. '4.8', '3.6'). If omitted, defaults to the latest available version."`
	Section  string `json:"section,omitempty" jsonschema:"GFM section name to extract (e.g. 'Methods', 'Properties', 'Signals'). Case-insensitive. Omit to return the full file."`
}

// makeGetDocumentationFile returns the handler for get_documentation_file.
func makeGetDocumentationFile(meta *docs.VersionMetadata, store docs.DocStoreReader, docsRoot string) mcp.ToolHandlerFor[getDocFileArgs, struct{}] {
	return func(ctx context.Context, req *mcp.CallToolRequest, args getDocFileArgs) (*mcp.CallToolResult, struct{}, error) {
		version := args.Version
		if version == "" {
			if meta == nil {
				return errorResult("No version metadata available and no version specified."), struct{}{}, nil
			}
			version = meta.Latest
		}

		// Validate the path (prevents traversal attacks).
		cleanPath, err := docs.ValidateDocPath(args.FilePath)
		if err != nil {
			return errorResult(fmt.Sprintf("Invalid path: %v", err)), struct{}{}, nil
		}

		// Look up in the doc store using versioned relative path.
		// Error messages use relative paths only — never absolute filesystem paths.
		docKey := version + "/" + cleanPath
		content, ok := store.Get(docKey)
		if !ok {
			available := ""
			if meta != nil {
				available = fmt.Sprintf(" Available versions: %v.", meta.Versions)
			}
			return errorResult(fmt.Sprintf(
				"Documentation file not found: %s (version: %s).%s Use get_documentation_tree(version) to see available paths.",
				args.FilePath, version, available)), struct{}{}, nil
		}

		// Section extraction.
		if args.Section != "" {
			sectionContent, found := findSection(content, args.Section)
			if !found {
				sections := listSections(content)
				return errorResult(fmt.Sprintf(
					"Section %q not found. Available sections: %v.",
					args.Section, sections)), struct{}{}, nil
			}
			content = sectionContent
		}

		// Size warning for large files.
		const sizeWarnThreshold = 50_000
		resultContent := content
		if args.Section == "" && len(content) > sizeWarnThreshold {
			resultContent += fmt.Sprintf(
				"\n\n[Note: This file has %d characters. Use the 'section' parameter to request specific parts (e.g. section='Methods', section='Properties').]",
				len(content))
		}

		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: resultContent}},
		}, struct{}{}, nil
	}
}

type searchDocArgs struct {
	Query    string `json:"query" jsonschema:"Search query. Use keywords or short phrases. Supports multiple words."`
	Version  string `json:"version,omitempty" jsonschema:"Filter to a specific Godot version (e.g. '4.8'). Omit to search all versions."`
	Category string `json:"category,omitempty" jsonschema:"Filter by top-level directory: 'classes', 'tutorials', etc. Omit to search all."`
	Limit    int    `json:"limit,omitempty" jsonschema:"Max results (default 10, max 50)."`
}

func makeSearchDocumentation(searcher *search.Searcher) mcp.ToolHandlerFor[searchDocArgs, struct{}] {
	return func(ctx context.Context, req *mcp.CallToolRequest, args searchDocArgs) (*mcp.CallToolResult, struct{}, error) {
		if args.Query == "" {
			return errorResult("Query is required. Provide a search term or phrase."), struct{}{}, nil
		}
		if searcher == nil {
			return errorResult("Search is not available. Documentation may not be loaded."), struct{}{}, nil
		}

		results := searcher.Search(args.Query, args.Version, args.Category, args.Limit)
		if len(results) == 0 {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{
					Text: "No documentation found matching your query. Try different keywords or use get_documentation_tree to browse available files.",
				}},
			}, struct{}{}, nil
		}

		data, err := json.MarshalIndent(results, "", "  ")
		if err != nil {
			return errorResult("Error formatting search results."), struct{}{}, nil
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: string(data)}},
		}, struct{}{}, nil
	}
}

// ─── GFM section parsing ──────────────────────────────────────────────────

var (
	// Up to three spaces: with four or more, Markdown reads a code block.
	gfmHeadingRe = regexp.MustCompile(`^ {0,3}(#{1,6})\s+(.+)$`)
	// Closing marks need a space before: "## C#" keeps its name.
	gfmClosingRe = regexp.MustCompile(`\s+#+$`)
	// No backtick can follow: "```text```" is inline code.
	gfmFenceRe = regexp.MustCompile("^(\\s*)(`{3,}|~{3,})([^`]*)$")
)

// heading is one ATX title of a GFM document ("## Methods").
type heading struct {
	line  int // index in the lines of the document
	level int
	text  string
}

// parseHeadings finds the titles of a document. Lines inside code samples are
// skipped, because "# comment" is not a title there.
func parseHeadings(lines []string) []heading {
	var found []heading
	for i := 0; i < len(lines); i++ {
		if end := fenceEnd(lines, i); end > i {
			i = end
			continue
		}
		m := gfmHeadingRe.FindStringSubmatch(lines[i])
		if m == nil {
			continue
		}
		text := gfmClosingRe.ReplaceAllString(strings.TrimSpace(m[2]), "")
		found = append(found, heading{line: i, level: len(m[1]), text: text})
	}
	return found
}

// fenceEnd returns the line that closes the code block opened at start, or -1
// when that line opens none. Both ends share the indentation: a fence without
// its pair is text, and must not hide the rest of the document.
func fenceEnd(lines []string, start int) int {
	open := gfmFenceRe.FindStringSubmatch(lines[start])
	if open == nil {
		return -1
	}
	for i := start + 1; i < len(lines); i++ {
		m := gfmFenceRe.FindStringSubmatch(lines[i])
		if m != nil && m[1] == open[1] && strings.HasPrefix(m[2], open[2]) && strings.TrimSpace(m[3]) == "" {
			return i
		}
	}
	return -1
}

// findSection locates a GFM section by heading name and returns its content.
// Matching is case-insensitive. Returns the content from after the heading
// line until the next heading of equal-or-higher level (fewer #'s) or EOF.
func findSection(content, name string) (string, bool) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", false
	}
	lines := strings.Split(content, "\n")
	headings := parseHeadings(lines)
	for i, h := range headings {
		if !strings.EqualFold(h.text, name) {
			continue
		}
		end := len(lines)
		for _, next := range headings[i+1:] {
			if next.level <= h.level {
				end = next.line
				break
			}
		}
		return strings.Join(lines[h.line+1:end], "\n"), true
	}
	return "", false
}

// listSections returns all GFM section headings (level >=2) found in the content.
// H1 is the class title and is excluded from the section list.
func listSections(content string) []string {
	var sections []string
	for _, h := range parseHeadings(strings.Split(content, "\n")) {
		if h.level >= 2 && h.text != "" {
			sections = append(sections, h.text)
		}
	}
	return sections
}

// ─── get_class_overview ─────────────────────────────────────────────────

type getClassOverviewArgs struct {
	Class   string `json:"class" jsonschema:"Class name e.g. Control, Node2D"`
	Version string `json:"version,omitempty" jsonschema:"Godot version string (e.g. '4.8'). If omitted, defaults to the latest available version."`
}

func makeGetClassOverview(store docs.DocStoreReader, meta *docs.VersionMetadata) mcp.ToolHandlerFor[getClassOverviewArgs, struct{}] {
	return func(ctx context.Context, req *mcp.CallToolRequest, args getClassOverviewArgs) (*mcp.CallToolResult, struct{}, error) {
		if args.Class == "" {
			return errorResult("Class name is required."), struct{}{}, nil
		}
		version := args.Version
		if version == "" {
			if meta == nil {
				return errorResult("No version metadata available and no version specified."), struct{}{}, nil
			}
			version = meta.Latest
		}
		// Try .md first, then .rst fallback.
		for _, ext := range []string{".md", ".rst"} {
			key := fmt.Sprintf("%s/classes/class_%s%s", version, strings.ToLower(args.Class), ext)
			content, ok := store.Get(key)
			if !ok {
				continue
			}
			ov, err := extractOverview(content)
			if err != nil {
				return errorResult(fmt.Sprintf("Error extracting overview: %v", err)), struct{}{}, nil
			}
			ov.Class = args.Class
			data, err := json.MarshalIndent(ov, "", "  ")
			if err != nil {
				return errorResult(fmt.Sprintf("Error formatting overview: %v", err)), struct{}{}, nil
			}
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: string(data)}},
			}, struct{}{}, nil
		}
		return errorResult(fmt.Sprintf("Class %q not found (version: %s). Use search_documentation or get_documentation_tree to discover available classes.", args.Class, version)), struct{}{}, nil
	}
}

func errorResult(msg string) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: msg}},
		IsError: true,
	}
}
