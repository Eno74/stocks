package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"strings"

	"stocks/internal/auth"
	"stocks/internal/discord"
	"stocks/internal/stocks"
	"stocks/internal/trading"
)

// tradingAlerts sends the auto-trading alerts (docs/trading.md 8) with the stocks bot to its own
// channel, STOCKS_DISCORD_TRADE_CHANNEL_ID; nil when that channel is empty or a value does not read,
// why logged by variable name only.
func tradingAlerts(publicURL string) *trading.Alerts {
	channel := os.Getenv("STOCKS_DISCORD_TRADE_CHANNEL_ID")
	if strings.TrimSpace(channel) == "" {
		log.Print("STOCKS_DISCORD_TRADE_CHANNEL_ID is empty: the Discord trading alerts are off")
		return nil
	}
	bot, err := discord.NewChannel(os.Getenv("STOCKS_DISCORD_BOT_TOKEN"), channel, "STOCKS_DISCORD_TRADE_CHANNEL_ID")
	if err != nil {
		log.Printf("%v: the Discord trading alerts are off", err)
		return nil
	}
	log.Print("Discord trading alerts: fills, rejections, halts and reconciliation mismatches")
	return trading.NewAlerts(bot.Send, publicURL)
}

// discordJobs are the Discord loops this server runs: the morning summary, the price and thesis
// alerts, the important-filing alerts and the breaking-news alerts, each when it can run. None runs
// without a bot token and channel (or with a malformed one) or without an owner; the summary also
// needs a valid STOCKS_DISCORD_SUMMARY_TIME, the price alerts Toss quotes and the news alerts KIS
// headlines. Why one is off is logged by variable name only.
func discordJobs(market *stocks.Server, publicURL string) []func(context.Context) {
	bot, err := discord.New(os.Getenv("STOCKS_DISCORD_BOT_TOKEN"), os.Getenv("STOCKS_DISCORD_CHANNEL_ID"))
	if err != nil {
		log.Printf("%v: the Discord morning summary and alerts are off", err)
		return nil
	}
	if bot == nil {
		log.Print("STOCKS_DISCORD_BOT_TOKEN and STOCKS_DISCORD_CHANNEL_ID are empty: the Discord morning summary and alerts are off")
		return nil
	}
	if !market.Enabled() {
		log.Print("STOCKS_OWNER_EMAIL is empty: the Discord morning summary and alerts are off")
		return nil
	}
	var jobs []func(context.Context)
	if at, err := stocks.ParseMorningTime(os.Getenv("STOCKS_DISCORD_SUMMARY_TIME")); err != nil {
		log.Printf("%v: the Discord morning summary is off", err)
	} else {
		log.Printf("Discord morning summary at %s (Seoul) on KRX trading days", at)
		jobs = append(jobs, func(ctx context.Context) { market.RunMorningSummary(ctx, at, publicURL, bot.Send) })
	}
	if alerts, err := market.PriceAlerts(publicURL, bot.Send); err != nil {
		log.Printf("%v: the Discord alerts are off", err)
	} else {
		log.Print("Discord price and thesis alerts during the KRX and US regular sessions")
		jobs = append(jobs, alerts)
	}
	filings, dart := market.FilingAlerts(publicURL, bot.Send)
	if dart {
		log.Print("Discord alerts of important watchlist filings from DART and EDGAR")
	} else {
		log.Print("DART_API_KEY is empty: Discord alerts of important watchlist filings from EDGAR only")
	}
	jobs = append(jobs, filings)
	if news, ok := market.NewsAlerts(publicURL, bot.Send); ok {
		log.Print("Discord alerts of breaking watchlist news from KIS headlines")
		jobs = append(jobs, news)
	} else {
		log.Print("KIS_APP_KEY or KIS_APP_SECRET is empty: the Discord breaking-news alerts are off")
	}
	return jobs
}

// weeklyReviewPath opens the page's weekly review tab (web lib/route.ts).
const weeklyReviewPath = "/#/review"

// weeklyReview is the weekly review loop (stocks.RunWeeklyReview) over api's ledger, posting each
// review to the trading channel (STOCKS_DISCORD_TRADE_CHANNEL_ID) with the stocks bot; without that
// channel or bot token the reviews are stored for the page only. Nil without an owner or with a
// malformed STOCKS_WEEKLY_REVIEW_TIME; why is logged by variable name only.
func weeklyReview(market *stocks.Server, api *trading.API, publicURL string) func(context.Context) {
	if !market.Enabled() {
		log.Print("STOCKS_OWNER_EMAIL is empty: the weekly review is off")
		return nil
	}
	at, err := stocks.ParseWeeklyTime(os.Getenv("STOCKS_WEEKLY_REVIEW_TIME"))
	if err != nil {
		log.Printf("%v: the weekly review is off", err)
		return nil
	}
	var post func(context.Context, []byte) error
	bot, err := discord.NewChannel(os.Getenv("STOCKS_DISCORD_BOT_TOKEN"), os.Getenv("STOCKS_DISCORD_TRADE_CHANNEL_ID"),
		"STOCKS_DISCORD_TRADE_CHANNEL_ID")
	switch {
	case err != nil:
		log.Printf("%v: the weekly review is stored for the page only", err)
	case bot == nil:
		log.Print("STOCKS_DISCORD_BOT_TOKEN and STOCKS_DISCORD_TRADE_CHANNEL_ID are empty: the weekly review is stored for the page only")
	default:
		post = bot.Send
		log.Printf("Discord weekly review on Sundays at %s (Seoul) in the trading channel", at)
	}
	link := ""
	if publicURL != "" {
		link = strings.TrimSuffix(publicURL, "/") + weeklyReviewPath
	}
	return func(ctx context.Context) { market.RunWeeklyReview(ctx, at, link, post, weeklyTrading(api)) }
}

// weeklyTrading reads the weekly review's trading part from api's ledger (trading.API.Week).
func weeklyTrading(api *trading.API) stocks.WeeklyTradingFunc {
	counts := func(cs []trading.WeekCount) []stocks.WeeklyCount {
		out := make([]stocks.WeeklyCount, len(cs))
		for i, c := range cs {
			out[i] = stocks.WeeklyCount(c)
		}
		return out
	}
	return func(ctx context.Context, from, to string) (stocks.WeeklyTrading, error) {
		w, err := api.Week(ctx, from, to)
		if err != nil {
			return stocks.WeeklyTrading{}, err
		}
		out := stocks.WeeklyTrading{Running: w.Running, Mode: string(w.Mode), Sleeves: make([]stocks.WeeklyBook, len(w.Sleeves)),
			Account: stocks.WeeklyBook(w.Account), SP500: w.SP500, Benchmark: w.Benchmark, Orders: counts(w.Orders), Held: counts(w.Held),
			Rejected: counts(w.Rejected), Halts: counts(w.Halts)}
		for i, b := range w.Sleeves {
			out.Sleeves[i] = stocks.WeeklyBook(b)
		}
		if c := w.AB; c != nil {
			book := func(r trading.BookRecord) stocks.WeeklyABBook {
				return stocks.WeeklyABBook{Return: r.Return, CAGR: r.CAGR, MaxDrawdown: r.MaxDrawdown, Volatility: r.Volatility,
					Sharpe: r.Sharpe, Sortino: r.Sortino, Calmar: r.Calmar, Turnover: r.Turnover}
			}
			v := c.Verdict
			out.AB = &stocks.WeeklyAB{From: c.From, To: c.To, Days: c.Days, MinDays: c.MinDays, Enough: c.Enough, A: book(c.A),
				B: book(c.B), ReturnGain: v.ReturnGain, SharpeGain: v.SharpeGain, DrawdownRise: v.DrawdownRise,
				DrawdownLimit: v.DrawdownLimit, Pass: v.Pass, Decision: string(c.Decision)}
		}
		return out, nil
	}
}

// tradingPanelPath opens the page with its trading panel, where the owner resumes (web lib/route.ts).
const tradingPanelPath = "/#trading"

// discordCommands answers the stocks bot's slash commands /정지, /상태 and /오늘 (docs/trading.md 6)
// through chat, replying with the trading channel's bot, and registers them in that channel's server in
// the background. Discord posts them to the public address (the interactions route of the local port,
// behind the application's signature). Nil, why logged by variable name only, without the
// application's public key, the bot token or the trading channel. Without a valid
// STOCKS_DISCORD_OWNER_ID every command is refused.
func discordCommands(ctx context.Context, access *auth.Server, chat *trading.Chat, questions *trading.Questions) http.Handler {
	if !access.DiscordEnabled() {
		log.Print("STOCKS_DISCORD_PUBLIC_KEY is empty or not a public key: the Discord commands are off")
		return nil
	}
	bot, err := discord.NewChannel(os.Getenv("STOCKS_DISCORD_BOT_TOKEN"), os.Getenv("STOCKS_DISCORD_TRADE_CHANNEL_ID"),
		"STOCKS_DISCORD_TRADE_CHANNEL_ID")
	if err != nil {
		log.Printf("%v: the Discord commands are off", err)
		return nil
	}
	if bot == nil {
		log.Print("STOCKS_DISCORD_BOT_TOKEN and STOCKS_DISCORD_TRADE_CHANNEL_ID are empty: the Discord commands are off")
		return nil
	}
	owner := strings.TrimSpace(os.Getenv("STOCKS_DISCORD_OWNER_ID"))
	if !discord.ValidUserID(owner) {
		log.Print("STOCKS_DISCORD_OWNER_ID is empty or not a user ID: the Discord commands refuse everyone")
		owner = ""
	}
	cmds := tradingCommands(chat, questions)
	go func() {
		if err := bot.RegisterCommands(ctx, cmds); err != nil {
			log.Printf("Discord commands: %v", err)
			return
		}
		log.Print("Discord commands /정지 /상태 /오늘 /질문 registered in the trading channel's server")
	}()
	return discord.NewCommands(ctx, bot, owner, cmds)
}

// tradingCommands is the slash commands of chat and questions. Discord cannot resume: that stays on the
// web.
func tradingCommands(chat *trading.Chat, questions *trading.Questions) []discord.Command {
	return []discord.Command{
		{Name: "정지", Description: "자동투자를 바로 정지합니다. 재개는 웹에서만 합니다",
			Option: &discord.Option{Name: "사유", Description: "정지 사유(감사 기록과 거래 알림에 남습니다)", MaxLength: 200},
			Run:    chat.Halt},
		{Name: "상태", Description: "엔진 모드, 정지 상태, 묶음별 평가액·오늘 손익, 미체결, 자동 정지 감시",
			Run: func(ctx context.Context, _ string) string { return chat.Status(ctx) }},
		{Name: "오늘", Description: "오늘의 판단·주문·체결·거절 요약",
			Run: func(ctx context.Context, _ string) string { return chat.Today(ctx) }},
		{Name: "질문", Description: "종목 질문을 평가자에게 넘깁니다. 답은 거래 채널에 올라옵니다",
			Option: &discord.Option{Name: "내용", Description: "종목과 질문(예: NVDA 다음 분기 실적에서 볼 것은?)", MaxLength: 520},
			Run:    questions.Ask},
	}
}

// tradingLink is the trading panel of the page at publicURL; "" without one.
func tradingLink(publicURL string) string {
	if publicURL == "" {
		return ""
	}
	return strings.TrimSuffix(publicURL, "/") + tradingPanelPath
}
