package callback

import "slices"

// BuiltInTools are the built-in tools that body, the request as the client sent it, asks for, whichever API it
// calls and whatever its provider makes of them (initialize_standard_built_in_tools_params): the
// web_search_options, else the first web search tool, and the first file search tool. A tool of another type with
// a search_context_size is taken for a web search, and a dated type (web_search_20250305) alone for none.
//
// They are body's own objects, not copies, so that what a guardrail masks in them later is masked here too.
func BuiltInTools(body map[string]any) BuiltInToolsParams {
	tools, _ := body["tools"].([]any)
	first := func(is func(tool map[string]any) bool) any {
		for _, t := range tools {
			if tool, ok := t.(map[string]any); ok && is(tool) {
				return tool
			}
		}
		return nil
	}
	var p BuiltInToolsParams
	if options, ok := body["web_search_options"].(map[string]any); ok {
		p.WebSearchOptions = options
	} else {
		p.WebSearchOptions = first(func(tool map[string]any) bool {
			_, sized := tool["search_context_size"]
			return sized || slices.Contains([]any{"web_search", "web_search_preview"}, tool["type"])
		})
	}
	p.FileSearch = first(func(tool map[string]any) bool { return tool["type"] == "file_search" })
	return p
}

// Logged is a copy of b as a log may hold it: without the credentials in it (see LoggedValue), which LiteLLM logs.
func (b BuiltInToolsParams) Logged() BuiltInToolsParams {
	b.WebSearchOptions, b.FileSearch = LoggedValue(b.WebSearchOptions), LoggedValue(b.FileSearch)
	return b
}
