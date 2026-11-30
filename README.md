# stocks

관심 종목을 고르면 시세·차트 옆에 "지금 이 종목이 어떤 상태인가"를 모아 보여 주는 개인용 주식 리서치 서비스다. Go 서버 하나가 여러 공개·증권사 API에서 자료를 모아 SQLite에 쌓고, 등급과 예상 범위를 계산해 React 화면에 준다. 주문·계좌·잔고 기능은 없다(조회 전용).

원래 개인 대시보드([Eno74/dashboard](https://github.com/Eno74/dashboard))의 한 화면이었고, 프로세스·데이터베이스·비밀값을 나누려고 이 저장소로 분리했다(`docs/design.md`).

## 화면

아래 화면은 **예시 데이터**다. 회사, 가격, 공시, 수급, 리포트, 뉴스가 모두 `-tags dev` 빌드가 지어낸 것이고 실제 시세나 실제 회사가 아니다(카드 아래 출처 문구는 실제 운영에서의 출처다). 직접 띄우는 방법은 '로컬에서 돌리기'에 있다.

| 홈 | 종목 |
|---|---|
| ![홈 탭: 시장 날씨, 지수, 관심 종목 순위, 기간 수익률, 등급 백테스트](docs/images/home.png) | ![종목 탭: 차트와 예상 범위, 공시·실적 타임라인, 수급, 증권사 리포트, 종합 등급](docs/images/stock.png) |

## 하는 일

- **시세와 차트**: 현재가, 일·주·월봉과 1·5·15분봉, 이동평균·일목균형표·거래량, 실시간 체결(서버의 웹소켓 연결 하나를 SSE로 중계).
- **종합 등급**: 모멘텀·밸류·퀄리티(와 참고용 어닝 리비전·수급)를 관심 종목 또는 고정 비교군(국내 대형주 122개, S&P 100) 안의 순위로 바꿔 5단계로 매긴다. 등급이 바뀐 이유와 최근 6개월 추이를 같이 보여 준다.
- **등급 백테스트**: 저장된 일봉으로 워크포워드 검증을 요청마다 계산한다. 판정은 통계(IC, Newey-West t, 부트스트랩)로 하고, 구별되지 않으면 그렇다고 적는다. 분석 과정은 `docs/grade-backtest-analysis.md`.
- **1개월 예상 범위**: 과거 변동성으로 21거래일 뒤 종가의 50·80·95% 범위와 ±5%·±10% 움직임의 확률을 내고, 실적 발표가 그 안에 있으면 분포를 넓힌다. 범위가 실제로 맞았던 비율을 함께 적는다.
- **공시·실적 타임라인**: 국내는 OpenDART, 미국은 SEC EDGAR의 최근 3년 공시를 실적·정기·수시·지분으로 나눠 차트 위 점과 목록으로 보여 주고, 다음 실적 발표일을 추정한다.
- **관심 종목 기간 수익률**: 1일부터 연초 이후까지 한 표로 비교한다.
- **투자 가설**: 종목에 방향·목표가·기한·근거를 적으면 그때 가격을 고정하고, 이후 종가로 진행 중·달성·기한 만료를 판정한다(장중 고가·저가는 보지 않음, 분할 뒤에도 작성 시점 가격 기준으로 비교). 목표가와 기한은 고칠 수 없고 메모만 고친다.
- **수급, 증권사 리포트, 재무 지표, 뉴스 제목, 종목 일정**(실적·배당·보호예수)과 **시장 일정**(FOMC, CPI, 옵션 만기).
- **시장 날씨와 보조 심리 지표**: 금리차·하이일드 스프레드·VIX·10년물로 위험 신호를 세고, 풋/콜 비율·VKOSPI 같은 참고 지표를 따로 보여 준다.

설계 원칙 몇 가지: 미수집·빈 결과·실패를 서로 다른 상태로 보여 준다. 값이 없으면 이유를 적는다. 추정치에는 "예상"을 붙인다. 화면의 모든 숫자에 출처와 기준 시각을 단다.

## 구조

```
브라우저 (React, 같은 origin) ── /api ──▶ Go 서버 ──▶ SQLite (stocks.db)
                                           │
                                           └─ 수집기 ──▶ 토스·한투·OpenDART·EDGAR·FRED·ECOS·…
```

| 경로 | 맡은 일 |
|---|---|
| `cmd/server` | 실행 파일: 조립, 정적 파일, 일일 백업. `server backtest …`는 DB 파일로 백테스트만 돌리고, `server import …`는 대시보드 백업에서 주식 자료를 가져온다 |
| `internal/auth` | Google 로그인, 서버 세션, 허용 목록, CSRF·응답 보안 헤더 |
| `internal/stocks` | `/api/stocks/*`와 수집기(일봉, 컨센서스, 재무, 수급, 일정, 공시, 뉴스, 시장 날씨, 심리 지표), 등급·백테스트·범위 계산 |
| `internal/economy` | 한국은행 ECOS 조회 |
| `internal/store`, `internal/shared`, `internal/ratelimit` | SQLite 열기와 스키마, 공용 도우미, 요청 수 제한 |
| `web/` | Vite + React + TypeScript 화면. `src/stocks`에 화면·요청·타입·계산과 테스트 |
| `deploy/`, `scripts/deploy*.sh` | ser8 설치 스크립트(root, 한 번), 대시보드 자료 가져오기 스크립트(root), 대시보드에서 넘겨받는 전환 스크립트(root, `switch-over.sh`), systemd 유닛(서비스·터널), 환경 파일 틀, 배포 스크립트 |
| `docs/` | `design.md`(분리 설계와 로그인), `architecture.md`(모듈, 수집기, API, 환경변수, 시세 약관), `data-model.md`, `grade-backtest-analysis.md`, `migration-plan.md`(이전 순서), `deploy.md`(설치·배포), `owner-checklist.md`(소유자가 할 일), `dashboard-cleanup.md`(대시보드 정리) |

기술 스택: Go 1.27(표준 `net/http`), SQLite(`modernc.org/sqlite`, cgo 없음), 웹소켓 클라이언트 `github.com/coder/websocket`, React 19, TypeScript, Vite, Vitest, Biome. 의존성은 이것뿐이다.

### 로그인과 요청 보호

- 전용 Google OAuth 클라이언트(인가 코드, state·PKCE). 범위는 `openid email`뿐이고 Google 토큰은 저장하지 않는다.
- 허용 목록(`STOCKS_OWNER_EMAIL`, 선택적으로 `STOCKS_MEMBER_EMAILS`)에 있는 계정만 로그인한다. 목록은 요청마다 다시 확인하므로 뺀 계정은 바로 접근을 잃는다.
- 세션은 서버에 있다(쿠키 값의 SHA-256만 저장). 쿠키는 `__Host-stocks_session`, `Secure`·`HttpOnly`·`SameSite=Lax`, 30일(쓰는 동안 연장, 최대 90일).
- 상태를 바꾸는 요청은 ① `Origin`이 `STOCKS_PUBLIC_URL`과 같거나 `Sec-Fetch-Site: same-origin`이고 ② 세션에 묶인 `X-CSRF-Token`이 맞아야 한다.
- 모든 응답에 CSP(`default-src 'self'`), `X-Frame-Options: DENY`, `nosniff`, `Referrer-Policy: no-referrer`, HSTS.
- 증권사 키는 서버 환경변수로만 읽고 시세 조회에만 쓴다. 키·토큰·상위 응답 본문은 로그에 남기지 않는다.

이유와 대시보드와의 차이는 `docs/design.md` 4절에 있다.

## 로컬에서 돌리기 (예시 데이터)

Go 1.27 이상, Node 22.12 이상이 필요하다. 키는 하나도 필요 없다.

```sh
npm --prefix web ci
npm --prefix web run build
STOCKS_DEMO=1 go run -tags dev ./cmd/server
# http://localhost:8092/dev 에서 "Sign in as the dev account"
```

- `-tags dev` 빌드는 루프백 주소에서만 뜨고, Google 없이 들어가는 테스트 로그인(`/dev`)이 생긴다. 이 코드는 배포용 빌드에 컴파일되지 않는다.
- `STOCKS_DEMO=1`이면 같은 프로세스 안의 가짜 상위 서버와 미리 채운 표로 돈다. 어떤 제공자도 부르지 않고, DB는 임시 디렉터리에 매번 새로 만든다. 시작하고 몇 초 뒤 일봉 수집과 등급 계산이 끝난다.
- 세션 쿠키가 `Secure`라서 `http://localhost`에서 그것을 받는 브라우저(Chrome, Firefox)로 연다. Safari는 받지 않는다.
- 화면을 고치면서 볼 때는 `npm --prefix web run dev`를 같이 띄운다. `/api`를 `http://localhost:8092`로 넘긴다(`STOCKS_API_PROXY`로 바꿈). 로그인은 서버 주소의 `/dev`에서 하고(쿠키는 포트와 무관하게 `localhost`에 붙는다) 화면은 Vite 주소로 연다.

## 검증

```sh
test -z "$(gofmt -l .)" && go vet ./... && go vet -tags dev ./...
go test ./...
go test -tags dev ./cmd/... ./internal/auth/... ./internal/stocks/...
npm --prefix web run compile && npm --prefix web test && npm --prefix web run lint && npm --prefix web run build
node scripts/third-party-notices.mjs --check
```

CI(`.github/workflows/ci.yml`)가 같은 것을 돌리고, 배포용 실행 파일에 dev 코드가 없는지도 확인한다. 테스트는 상위 API를 `httptest` 서버로 대신하며 네트워크를 쓰지 않는다.

## 실제 자료로 돌리기

`deploy/server.env.example`의 변수를 채워 배포용 빌드(`go build ./cmd/server`)를 띄운다. 필수는 `STOCKS_PUBLIC_URL`, `GOOGLE_CLIENT_ID`, `GOOGLE_CLIENT_SECRET`, `STOCKS_OWNER_EMAIL`이고, 제공자 키는 있는 만큼만 그 기능이 켜진다(없는 출처의 카드는 "설정되지 않음"으로 나온다). 변수 목록은 `docs/architecture.md` 4절, ser8에 올리는 절차는 `docs/owner-checklist.md`와 `docs/deploy.md`. `server import …`는 대시보드 백업의 주식 자료를 새 DB로 옮긴다(`docs/migration-plan.md` 2절).

이 서비스는 **키를 가진 본인과 가족 몇 사람이 쓰는 비공개 서비스**다. 아래 '데이터 출처'의 약관 때문에 시세를 다른 사람에게 보여 주는 공개 서비스로 열 수 없고, 가족 계정에 시세를 보여 주는 것도 약관상 위험이 있다(`docs/architecture.md` 5절 '구성원 계정').

## 데이터 출처

모두 조회 전용이다. 키는 각자 발급받아 서버 환경변수에 둔다.

| 출처 | 쓰는 곳 | 키 |
|---|---|---|
| 토스증권 Open API | 현재가, 일봉·분봉, 국내 지수, 환율, 종목 목록, 실시간 체결 | `TOSS_CLIENT_ID`, `TOSS_CLIENT_SECRET` |
| 한국투자증권 Open API | 미국 지수, 국내 컨센서스(투자의견·목표주가·추정 EPS), 재무 지표, 수급·공매도·대차, 뉴스 제목, 코스피200 ATM 내재변동성 | `KIS_APP_KEY`, `KIS_APP_SECRET` |
| 금융감독원 OpenDART | 국내 공시 목록, 사업보고서 재무, 실적 발표일 추정 | `DART_API_KEY` |
| SEC EDGAR | 미국 공시, XBRL 재무, 실적 발표일 추정 | 없음(연락처를 User-Agent로 보냄) |
| 공공데이터포털(금융위원회, 한국거래소 자료, 공공누리 제4유형) | 배당·보호예수, 코스피200 옵션 풋/콜, VKOSPI | `DATA_GO_KR_API_KEY` |
| Alpha Vantage | 미국 실적 발표일, EPS 추정치 | `ALPHAVANTAGE_API_KEY` |
| FRED(세인트루이스 연준) | 금리차, 하이일드 스프레드, VIX, 10년물, Cboe 변동성 지수 | `FRED_API_KEY` |
| 한국은행 ECOS | 기준금리·환율·물가·국고채, 원/달러 추이, 반도체 생산자물가 | `ECOS_API_KEY` |
| FINRA | 미국 일별 공매도 거래량 | 없음 |

- This product uses the FRED® API but is not endorsed or certified by the Federal Reserve Bank of St. Louis.
- 토스증권과 한국투자증권의 Open API 약관은 시세를 본인만 쓰게 하고 제3자 제공·배포를 금지한다. 그래서 이 저장소의 화면과 테스트 자료에는 실제 시세가 없고, 서비스는 비공개다. 가족 계정에 대한 검토까지 `docs/architecture.md` 5절(법률 자문 아님).
- 화면의 등급, 예상 범위, 백테스트는 공개 자료로 만든 참고용 계산이며 투자 권유가 아니다.

## 라이선스

MIT(`LICENSE`). 가져다 쓴 Go 모듈·npm 패키지의 고지는 `THIRD_PARTY_NOTICES.txt`(배포 웹에는 `web/dist/THIRD_PARTY_NOTICES.txt`)에 있고, 의존성을 바꾸면 `node scripts/third-party-notices.mjs`로 다시 만든다.
