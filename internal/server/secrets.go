package server

import (
	"context"
	"errors"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"gemfingers/internal/runtime"
	"gemfingers/internal/secretfile"
)

// hideValues is the last filter for the values of secret files, for stdio and
// HTTP. The tools hide them before, where they still see the whole text. Every
// result that holds a text of the workspace has a case here. The list of tools
// has none, because all of it is written in this program.
func hideValues(rt *runtime.Runtime) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if rt == nil {
				return next(ctx, method, req)
			}
			values := secretfile.For(rt.Workspace)
			values.Refresh()
			result, err := next(ctx, method, req)
			if err != nil { // The result can be a nil pointer in an interface then.
				return result, hideError(values, err)
			}
			switch r := result.(type) {
			case *mcp.CallToolResult:
				for _, item := range r.Content {
					if text, ok := item.(*mcp.TextContent); ok {
						text.Text = values.Net(text.Text)
					}
				}
			case *mcp.InitializeResult:
				hidden := *r
				hidden.Instructions = values.Net(r.Instructions)
				return &hidden, nil
			case *mcp.DiscoverResult:
				hidden := *r
				hidden.Instructions = values.Net(r.Instructions)
				return &hidden, nil
			}
			return result, nil
		}
	}
}

// hideError keeps an error as it is when it shows no value.
func hideError(values *secretfile.Values, err error) error {
	text := values.Net(err.Error())
	if text == err.Error() {
		return err
	}
	var wire *jsonrpc.Error
	if errors.As(err, &wire) {
		return &jsonrpc.Error{Code: wire.Code, Message: text}
	}
	return errors.New(text)
}
