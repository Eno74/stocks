package main

import (
	"context"
	"log"
	"os"

	"stocks/internal/discord"
	"stocks/internal/stocks"
)

// discordJobs are the Discord loops this server runs: the morning summary and the price and thesis
// alerts, each when it can run. Neither runs without a bot token and channel (or with a malformed
// one) or without an owner; the summary also needs a valid STOCKS_DISCORD_SUMMARY_TIME and the
// alerts Toss quotes. Why one is off is logged by variable name only.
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
	return jobs
}
