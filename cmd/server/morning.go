package main

import (
	"context"
	"log"
	"os"

	"stocks/internal/discord"
	"stocks/internal/stocks"
)

// morningSummary is the Discord morning summary loop, or nil when it is off: no bot token and
// channel, a malformed value, or no owner. Why it is off is logged by variable name only.
func morningSummary(market *stocks.Server, publicURL string) func(context.Context) {
	bot, err := discord.New(os.Getenv("STOCKS_DISCORD_BOT_TOKEN"), os.Getenv("STOCKS_DISCORD_CHANNEL_ID"))
	if err != nil {
		log.Printf("%v: the Discord morning summary is off", err)
		return nil
	}
	if bot == nil {
		log.Print("STOCKS_DISCORD_BOT_TOKEN and STOCKS_DISCORD_CHANNEL_ID are empty: the Discord morning summary is off")
		return nil
	}
	at, err := stocks.ParseMorningTime(os.Getenv("STOCKS_DISCORD_SUMMARY_TIME"))
	if err != nil {
		log.Printf("%v: the Discord morning summary is off", err)
		return nil
	}
	if !market.Enabled() {
		log.Print("STOCKS_OWNER_EMAIL is empty: the Discord morning summary is off")
		return nil
	}
	log.Printf("Discord morning summary at %s (Seoul) on KRX trading days", at)
	return func(ctx context.Context) { market.RunMorningSummary(ctx, at, publicURL, bot.Send) }
}
