[한국어](README.md) · [English](README.en.md) · [简体中文](README.zh.md) · 日本語

# stocks

自分用の株の画面。気になる銘柄の株価、開示、決算、需給をまとめて見る。

<p align="center">
  <a href="docs/images/stock.webp"><img src="docs/images/stock.webp" width="600" alt="銘柄画面：ウォッチリスト、開示の印と1か月の予想レンジが入ったチャート、当日の株価"></a>
</p>

韓国株と米国株に対応している。チャートには開示と決算発表の日が出る。投資の仮説を書いておくと、当たったかどうかをあとで終値で判定する。朝のまとめと価格アラートは Discord に送る。自動売買は仮想口座でだけ動かしていて、実際の注文はロックしてある。ほかの画面は [docs/screens.md](docs/screens.md)（韓国語）にある。

使うのは自分だけなのでログインはなく、Tailscale の中でしか開けない。画面の会社と株価は架空のもの。実際の株価データは再配布しておらず、投資を勧めるものでもない。

## 実行

Go 1.27 以上と Node.js 22.12 以上が必要。

```sh
npm --prefix web ci
npm --prefix web run build
STOCKS_DEMO=1 go run -tags dev ./cmd/server
```

localhost:8092 でダミーデータの画面が開く。API キーはいらない。

サーバーは Go と SQLite、画面は React。機能の詳細とデータの出典は [docs/features.md](docs/features.md)（韓国語）。[MIT](LICENSE)。
