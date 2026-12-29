[한국어](README.md) · [English](README.en.md) · 简体中文 · [日本語](README.ja.md)

# stocks

我自己用的股票页面。自选股的行情、公告、财报和资金流向都放在一起看。

<p align="center">
  <a href="docs/images/stock.webp"><img src="docs/images/stock.webp" width="600" alt="个股页面：自选股列表、标有公告和未来一个月预测区间的走势图、当日行情"></a>
</p>

韩股和美股都能看。走势图上会标出公告和财报发布日。写下投资假设后，之后会按收盘价判定对错。每日早报和价格提醒发到 Discord。自动交易只在虚拟账户里跑，实盘下单是锁住的。其他页面见 [docs/screens.md](docs/screens.md)（韩语）。

只有我一个人用，所以没有登录，只能在 Tailscale 网络内打开。截图里的公司和行情都是假的。真实行情不会对外分发，这里的内容也不是投资建议。

## 运行

需要 Go 1.27 和 Node.js 22.12 或更高版本。

```sh
npm --prefix web ci
npm --prefix web run build
STOCKS_DEMO=1 go run -tags dev ./cmd/server
```

启动后打开 localhost:8092，里面是假数据，不需要 API 密钥。

服务端是 Go 和 SQLite，页面是 React。功能细节和数据来源见 [docs/features.md](docs/features.md)（韩语）。[MIT](LICENSE)。
