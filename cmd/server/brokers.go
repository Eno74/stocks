package main

import (
	"stocks/internal/brokerapi/kis"
	"stocks/internal/brokerapi/toss"
	"stocks/internal/stocks"
)

// marketBrokers builds the broker clients from the environment and hands stocks their market-data
// capabilities only. The order capability is not built (docs/trading.md 3).
func marketBrokers() stocks.Brokers {
	var b stocks.Brokers
	if c := toss.FromEnv(); c != nil {
		b.Toss = c.Market()
	}
	if c := kis.FromEnv(); c != nil {
		b.KIS = c.Market()
	}
	return b
}
