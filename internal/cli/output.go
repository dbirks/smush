package cli

import (
	"encoding/json"
	"fmt"
	"io"
)

func (app *App) Print(v any, human func(io.Writer)) {
	if app.JSON {
		_ = json.NewEncoder(app.Out).Encode(map[string]any{"schema": "smush.cli/v1", "ok": true, "data": v})
		return
	}
	human(app.Out)
}
func (app *App) Stream(v any) { _ = json.NewEncoder(app.Out).Encode(v) }
func (app *App) printError(err error) {
	p := problemFrom(err)
	if p == nil {
		p = internalProblem(err)
	}
	if app.JSON {
		_ = json.NewEncoder(app.Out).Encode(map[string]any{"schema": "smush.cli/v1", "ok": false, "error": p})
		return
	}
	fmt.Fprintln(app.Err, p.Message)
}
