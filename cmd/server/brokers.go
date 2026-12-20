package main

import (
	"stocks/internal/brokerapi/kis"
	"stocks/internal/brokerapi/toss"
	"stocks/internal/stocks"
)

// brokerClients are the broker clients of this process, built once from the environment; nil when
// their keys are empty. Toss keeps one valid token per client, so the page's market data, the trading
// engine's quotes and a live engine's orders share one client.
type brokerClients struct {
	toss *toss.Client
	kis  *kis.Client
}

func newBrokerClients() brokerClients {
	return brokerClients{toss: toss.FromEnv(), kis: kis.FromEnv()}
}

// market hands stocks the market-data capabilities only. The order capability is built in one place,
// for a live engine the owner allowed (armLive, docs/trading.md 3).
func (b brokerClients) market() stocks.Brokers {
	var m stocks.Brokers
	if b.toss != nil {
		m.Toss = b.toss.Market()
	}
	if b.kis != nil {
		m.KIS = b.kis.Market()
	}
	return m
}
