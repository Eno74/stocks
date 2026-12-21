package trading

import (
	"context"
	"regexp"
	"time"

	"stocks/internal/shared"
)

// NameFunc returns the names of symbols; a symbol without one is absent. cmd/server passes the stocks
// service's Toss names, cached for the server's life.
type NameFunc func(ctx context.Context, symbols []string) map[string]string

// stockMark stands for symbol in an alert or a Discord reply until labelStocks names it, so the names
// are looked up where the text leaves (the alert sender, the reply), never in the engine's check.
func stockMark(symbol string) string { return "\x00" + symbol + "\x00" }

var stockMarkRe = regexp.MustCompile("\x00([^\x00]*)\x00")

// nameTimeout bounds one names lookup; past it the symbols stand alone.
const nameTimeout = 5 * time.Second

// labelStocks replaces the marked symbols of text with their labels (shared.StockLabel: "삼성전자(005930)"),
// the symbol alone without names or for one names does not know.
func labelStocks(ctx context.Context, names NameFunc, text string) string {
	marks := stockMarkRe.FindAllStringSubmatch(text, -1)
	if len(marks) == 0 {
		return text
	}
	var known map[string]string
	if names != nil {
		symbols := make([]string, 0, len(marks))
		for _, m := range marks {
			symbols = append(symbols, m[1])
		}
		ctx, cancel := context.WithTimeout(ctx, nameTimeout)
		known = names(ctx, symbols)
		cancel()
	}
	return stockMarkRe.ReplaceAllStringFunc(text, func(m string) string {
		symbol := m[1 : len(m)-1]
		return shared.StockLabel(symbol, known[symbol])
	})
}
