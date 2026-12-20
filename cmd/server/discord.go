package main

import (
	"context"
	"log"
	"os"
	"strings"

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
