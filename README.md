한국어 · [English](README.en.md) · [简体中文](README.zh.md) · [日本語](README.ja.md)

# stocks

내가 쓰는 주식 화면. 관심 종목의 시세, 공시, 실적, 수급을 한곳에서 본다.

<p align="center">
  <a href="docs/images/stock.webp"><img src="docs/images/stock.webp" width="600" alt="종목 화면: 관심 종목 목록, 공시 표시와 1개월 예상 범위가 있는 차트, 오늘 시세"></a>
</p>

국내와 미국 종목을 본다. 차트에 공시와 실적 발표일을 표시하고, 투자 가설을 적어 두면 나중에 종가로 맞았는지 판정한다. 아침 요약과 가격 알림은 디스코드로 보낸다. 자동투자는 가상 계좌로만 돌리고 실주문은 잠겨 있다. 다른 화면은 [docs/screens.md](docs/screens.md)에 있다.

혼자 쓰는 거라 로그인이 없고 Tailscale 안에서만 열린다. 화면에 있는 회사와 시세는 가짜다. 실제 시세는 재배포하지 않으며, 투자 권유가 아니다.

## 실행

Go 1.27 이상과 Node.js 22.12 이상이 필요하다.

```sh
npm --prefix web ci
npm --prefix web run build
STOCKS_DEMO=1 go run -tags dev ./cmd/server
```

localhost:8092에서 가짜 데이터로 뜬다. API 키는 필요 없다.

서버는 Go와 SQLite, 화면은 React. 자세한 기능과 데이터 출처는 [docs/features.md](docs/features.md). [MIT](LICENSE).
