# 대시보드 정리 계획

> **2026-12-21부터 stocks는 tailnet 안에서만 열린다.** 공개 주소(`stocks.eno74.party`, Cloudflare 터널)와 Google 로그인은 없어졌다(`design.md` 4절, `container-cutover.md` 'tailnet'). 이 문서의 Google OAuth·터널·로그인·401 확인 단계는 그 전의 기록이다.

대시보드(`Eno74/dashboard`)에서 주식 기능을 빼고 링크와 요약 카드만 남기는 순서다. 이 저장소에서는 대시보드 코드를 바꾸지 않는다. 아래 '지울 것'의 파일·심볼 이름은 분리 당시(대시보드 `main`의 `e2e91c8`)의 것이고, 대시보드 저장소에서 작업할 때 다시 확인한다. 전체 이전 순서는 `migration-plan.md`, 소유자의 손이 드는 단계는 `owner-checklist.md`.

소유자 결정(2026-11-29): 대시보드에는 **링크와 요약 카드**를 남긴다. 이 부분은 끝났다: 전환 스위치·링크·요약 카드가 dashboard #107로 들어가 배포됐고(2026-11-30), 요약 API(`design.md` 7절의 `GET /api/summary`)는 이 저장소에 배포돼 있다. 남은 것은 스위치를 켜는 일(`owner-checklist.md` 9단계)과 그 뒤의 제거다.

## 순서

```mermaid
flowchart TD
  Z["끝남: dashboard #107 (전환 스위치 + 링크 + 요약 카드),<br/>stocks의 GET /api/summary"] --> A["1. 키 전환: sudo bash deploy/switch-over.sh<br/>(DASHBOARD_STOCKS_URL과 요약 토큰을 넣고 키를 옮김)"]
  A --> B["며칠 사용: 등급이 매일 쌓이고 백업이 생기는지"]
  B --> C["2. 대시보드 PR: 주식 코드 제거"]
  C --> F["3. 소유자: 대시보드 DB의 주식 표 지우기 (선택)"]
  C --> G["4. 소유자: 대시보드 server.env 정리"]
```

1. **키 전환(전환 스위치)**: `deploy/switch-over.sh`가 대시보드 `server.env`에 두 변수 `DASHBOARD_STOCKS_URL=https://stocks.eno74.party`와 `DASHBOARD_STOCKS_SUMMARY_TOKEN`(stocks의 `STOCKS_SUMMARY_TOKEN`과 같은 값)을 넣고 재시작한다. **`DASHBOARD_STOCKS_EMAIL`은 그대로 둔다**(스위치가 켜진 뒤에는 요약 카드를 볼 계정을 정하는 값이고, 비우면 아무에게도 요약이 보이지 않는다). 스위치가 켜진 대시보드는 `internal/stocks`를 만들지 않는다: 주식 수집·실시간 연결이 없고 `/api/stocks/*`는 404다. 되돌리기는 `sudo bash deploy/switch-over.sh --rollback`(`DASHBOARD_STOCKS_URL`의 값을 지우고 재시작. 그 전에 stocks의 키를 뺀다).
2. **PR 주식 코드 제거**: 아래 '지울 것' 전부. 스위치가 켜진 상태에서는 이미 쓰이지 않는 코드다. 대시보드 DB와 운영 `server.env`는 건드리지 않는다(표 정의만 빠지고 기존 표는 DB에 남는다). 이 PR 뒤에는 `DASHBOARD_STOCKS_URL`을 지워도 대시보드가 주식을 다시 맡지 못한다: 되돌리기는 PR 되돌리기와 재배포다.
3. **표 삭제(선택, 소유자 결정)**: 하려면 대시보드 백업 하나를 따로 보관한 뒤 `DROP TABLE` 마이그레이션. 거둬들인 표(`stock_broker_links` 포함)를 지우면 `DASHBOARD_BROKER_KEY`도 뺀다. 되돌릴 수 없으므로 마지막에 한다.
4. **환경 파일 정리(소유자)**: 제거 PR 배포 뒤 대시보드 `server.env`에서 '지울 환경변수'를 뺀다.

## 지울 것 (제거 PR)

dashboard #107이 더한 것(`internal/stockslink`, `web/src/stockslink`, `/api/stocks-link`, `/api/stocks-summary`, 요약 카드)은 남긴다.

서버:

- `internal/stocks/` 전체와 `cmd/server/main.go`의 `stocks` 필드·`Register`·`New`·`Start`·`backtest` 하위 명령.
- `internal/store/store.go`의 주식 마이그레이션(`addConsensusReportDateColumn`, `widenGradeBasis`)과 그 테스트(`store_test.go`).
- `internal/store/schema.sql`의 주식 표 정의 16개(`stock_*`, `market_series`, `market_sentiment`)와 거둬들인 표 4개(`stock_accounts`, `stock_trades`, `stock_rules`, `stock_broker_links`). 정의만 빼면 기존 DB의 표는 남는다(순서 3).
- `internal/economy/`는 **남긴다**(경제 지표 위젯). `stocks` → `economy` 예외 문장만 문서에서 뺀다. `/api/economy/usdkrw`와 `RatePoint`·`getUsdKrwHistory`는 주식 홈만 썼으므로 뺀다.
- `go.mod`의 `github.com/coder/websocket`(토스 웹소켓만 썼다) → `go mod tidy`, `THIRD_PARTY_NOTICES.txt` 다시 생성.
- `cmd/server/accounts_test.go`의 주식 경로 검사, `internal/testutil`에서 주식 테스트만 쓰던 것.

웹:

- `web/src/stocks/` 전체, `web/src/widgets/StocksWidget.tsx`·`StockChange.tsx`, `widgets/registry.ts`의 `stocks` 줄(링크 카드로 바꿈, 아래), `dashboard/dashboard.css`의 주식 강조색 줄, `widgets/widgets.css`의 `.stock-*`·`.stocks-widget*` 규칙.
- `App.tsx`의 `stocks` 경로, `main.tsx`의 `stocks.css`, `lib/route.ts`의 `STOCKS_HASH`·`stocksViewOf`·`stocksHash`와 테스트, `lib/layoutConfig.ts`의 `stocksHome`·`stocksDetail`·`stocksSchedule`, `layout/LayoutPage.tsx`의 주식 미리보기.
- `lib/cache.ts`의 `stocks*` 캐시와 형식 검사 import, `lib/refresh.ts`의 `stocks*` 대상, `sources/server/index.ts`의 `refreshStocks*`, `bootstrap.ts`의 주식 주기 갱신, 해당 테스트(`cache.test.ts`, `sources/server/index.test.ts`, `portalTransition.test.ts`의 주식 부분).
- 남길 것: `lib/markets.ts`의 경제 지표 도우미, `lib/model.ts`의 `EconomyIndicator`. 브라우저에 남은 `dashboard:cache:stocks*` 키는 `isAccountCacheKey`가 이미 지우므로 그 목록의 이름은 빼지 않는다.

문서·설정:

- `README.md`의 주식 관련 데이터·기술 스택·배치 행, `docs/architecture.md`의 주식 절·API 행·환경변수 행·'주식 계정 설정'·시세 약관 검토, `docs/data-model.md`의 주식 표·캐시 키·타입, `docs/grade-backtest-analysis.md`(이 저장소로 옮겨 옴), `AGENTS.md`의 `stocks` 언급.
- `.env.example`에서 아래 환경변수.
- 대시보드 이슈 #104를 이 PR로 닫는다.

## 지울 환경변수 (순서 4, 운영 파일은 소유자)

`DASHBOARD_STOCKS_MEMBERS`, `TOSS_CLIENT_ID`, `TOSS_CLIENT_SECRET`, `KIS_APP_KEY`, `KIS_APP_SECRET`, `ALPHAVANTAGE_API_KEY`, `DART_API_KEY`, `DATA_GO_KR_API_KEY`, `FRED_API_KEY`. 표를 지운 뒤라면 `DASHBOARD_BROKER_KEY`도.

남기는 것: `ECOS_API_KEY`(경제 지표 위젯), `DASHBOARD_STOCKS_EMAIL`(요약 카드를 볼 계정), `DASHBOARD_STOCKS_URL`, `DASHBOARD_STOCKS_SUMMARY_TOKEN`. 어느 키를 스위치가 켜진 대시보드가 쓰는지는 `deploy.md` '어느 키를 누가 쓰나'.

## 이미 들어간 것 (dashboard #107)

**전환과 링크.** `DASHBOARD_STOCKS_URL`이 있으면 `GET /api/stocks-link`가 그 주소를 알려 주고, 웹은 주식 위젯(타입 이름 `stocks`는 그대로라 저장된 배치가 깨지지 않는다)을 요약 카드로 바꾸며 `#/stocks…` 주소(옛 북마크 포함)를 stocks의 같은 화면으로 넘긴다. 링크로 여는 것은 최상위 이동이라 stocks의 세션 쿠키(`SameSite=Lax`)가 실려 로그인 상태로 열린다(`design.md` 4절).

**요약 카드.** 계약은 `design.md` 7절이다.

- 대시보드 **서버**가 `GET https://stocks.eno74.party/api/summary`를 `Authorization: Bearer <DASHBOARD_STOCKS_SUMMARY_TOKEN>`으로 부른다. 그 값은 stocks의 `STOCKS_SUMMARY_TOKEN`과 같아야 한다(`openssl rand -base64 48`, 32자 미만이면 양쪽 다 꺼 둔다). 브라우저는 stocks를 직접 부르지 않는다(CORS 없음).
- 대시보드의 `GET /api/stocks-summary`가 그 응답에서 계약의 필드만 넘긴다. **`DASHBOARD_STOCKS_EMAIL` 계정 세션에만** 답하고 다른 계정에는 403(시세를 소유자 아닌 계정에 보여 주면 제3자 제공이다, `architecture.md` 5절). 스위치가 꺼져 있으면 404, 토큰이 없거나 32자 미만이면 503, stocks가 답하지 못하면 502.
- 서버에서 성공 1분·실패 15초 캐시, 시간 초과 5초, 리디렉트를 따르지 않는다. stocks가 실패하면 카드는 "주식 요약을 가져오지 못했습니다"와 링크만 보인다. 응답 본문과 토큰은 로그에 남기지 않는다.
- 카드 내용: 시장 날씨, 관심 종목 최대 20개의 현재가·등락률(`changeRate`, 퍼센트)·등급, 기준 시각(`asOf`). `price`·`changeRate`·`grade`·`asOf`·`weather`는 `null`일 수 있다(0이 아니라 "값 없음"으로 그린다). stocks에 시세 키가 없는 동안에는 저장된 마지막 종가이고 `name`은 종목 코드다.
- stocks 쪽: `GET /api/summary`, `STOCKS_SUMMARY_TOKEN`(SHA-256 상수 시간 비교, 없거나 32자 미만이면 503), 분당 60회 제한, 토큰이 다른 경로를 열지 않는다는 테스트(`cmd/server/summary_test.go`). 토큰은 `owner-checklist.md` 9단계의 스크립트가 양쪽에 넣는다(손으로는 `deploy.md` '요약 토큰').

## 확인

- 키 전환 뒤: 소유자로 로그인한 대시보드에서 요약 카드의 종목·등락률이 stocks 화면과 같다. 다른 계정으로는 카드에 요약이 없다(링크만). stocks를 멈추면 카드가 링크만으로 남는다. 대시보드의 `/api/stocks/watchlist`가 404, 경제 지표 위젯이 그대로.
- 제거 PR: 대시보드의 검증 전부, 배포 뒤 위와 같은 화면.
