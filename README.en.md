[한국어](README.md) · English · [简体中文](README.zh.md) · [日本語](README.ja.md)

# stocks

The stock page I use. It keeps prices, filings, earnings and money flows for the stocks I follow in one place.

<p align="center">
  <a href="docs/images/stock.webp"><img src="docs/images/stock.webp" width="600" alt="Stock page: watchlist, a chart with filing marks and a one-month expected range, and today's prices"></a>
</p>

It covers Korean and US stocks. The chart marks filings and earnings dates. If I write down an investment thesis, it later checks it against closing prices. A morning summary and price alerts go to Discord. Automated trading runs only on a virtual account, and real orders are locked. The other pages are in [docs/screens.md](docs/screens.md) (in Korean).

I'm the only user, so there is no login and it opens only inside Tailscale. The companies and prices in the screenshot are fake. Real market data is not redistributed, and nothing here is investment advice.

## Running it

You need Go 1.27 or later and Node.js 22.12 or later.

```sh
npm --prefix web ci
npm --prefix web run build
STOCKS_DEMO=1 go run -tags dev ./cmd/server
```

It comes up at localhost:8092 with fake data. No API keys needed.

The server is Go and SQLite, and the front end is React. Features and data sources are described in [docs/features.md](docs/features.md) (in Korean). [MIT](LICENSE).
