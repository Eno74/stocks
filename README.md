# stocks

[![Verify](https://github.com/Eno74/stocks/actions/workflows/ci.yml/badge.svg)](https://github.com/Eno74/stocks/actions/workflows/ci.yml)

관심 종목을 고르면 시세·차트 옆에 "지금 이 종목이 어떤 상태인가"를 모아 보여 주는 **개인용** 주식 리서치 서비스다. 소유자 한 사람만 쓴다. Go 서버 하나가 증권사·공공 API에서 자료를 모아 SQLite에 쌓고, 등급과 예상 범위를 계산해 React 화면에 준다. 주문·계좌·잔고 기능은 없다(조회 전용).

- **개인용이다. 소유자 한 사람만 쓴다.** 가입이 없고, 운영 서버는 소유자의 Google 계정 하나만 로그인한다. 공개한 것은 코드이고 서비스가 아니다.
- **시세를 공개하거나 재배포하지 않는다.** 증권사 Open API 약관이 시세를 본인만 쓰게 하고 제3자 제공·배포를 금지한다. 소유자 키로 받은 시세는 소유자에게만 보이고, 다른 계정에 보여 주는 기능은 없다. 이 저장소의 화면과 테스트 자료는 모두 지어낸 예시 데이터이고 실제 시세는 들어 있지 않다.
- **투자 권유가 아니다.** 등급, 예상 범위, 백테스트는 참고용 계산이다.

원래 개인 대시보드([Eno74/dashboard](https://github.com/Eno74/dashboard))의 한 화면이었고, 프로세스·데이터베이스·비밀값을 나누려고 이 저장소로 분리했다(`docs/design.md`).

## 화면

아래 화면은 모두 **예시 데이터**다. 회사, 종목 코드, 가격, 지수, 공시, 수급, 리포트, 뉴스, 가설이 전부 `-tags dev` 빌드가 지어낸 것이고 실제 회사나 실제 시세가 아니다. 종목 코드는 실제로 발급될 수 없는 형식(`0DEMO1`, `ACM1`)이라 어느 상장 종목과도 겹치지 않는다. 카드 아래 출처 문구는 실제 운영에서의 출처다. 직접 띄우는 방법은 '로컬에서 돌리기'에 있다.

**홈**: 시장 날씨, 지수, 관심 종목 등급 순위, 경제 지표와 일정.

![홈 탭: 시장 날씨, 지수, 관심 종목 순위, 경제 지표, 다가오는 일정](docs/images/home.png)

**종목**: 시세와 재무 지표, 차트와 1개월 예상 범위, 종합 등급, 그리고 공시·실적 타임라인(차트 아래의 점과 그 밑의 목록).

![종목 탭: 차트와 예상 범위, 종합 등급, 공시·실적 타임라인](docs/images/stock.png)

| 관심 종목 기간 수익률 | 투자 가설 |
|---|---|
| ![관심 종목 기간 수익률 표: 1일부터 연초 이후까지](docs/images/returns.png) | ![홈의 투자 가설 카드: 진행 중, 달성, 기한 만료, 취소](docs/images/theses-home.png) |

가설은 종목 화면에서 적는다. 목표가와 기한은 저장한 뒤 고칠 수 없다.

![종목 탭의 투자 가설 카드: 방향, 목표가, 기한, 근거 메모](docs/images/theses-stock.png)

## 하는 일

- **시세와 차트**: 현재가, 일·주·월봉과 1·5·15분봉, 이동평균·일목균형표·거래량, 실시간 체결(서버의 웹소켓 연결 하나를 SSE로 중계).
- **종합 등급**: 모멘텀·밸류·퀄리티(와 참고용 어닝 리비전·수급)를 관심 종목 또는 고정 비교군(국내 대형주 122개, S&P 100) 안의 순위로 바꿔 5단계로 매긴다. 등급이 바뀐 이유와 최근 6개월 추이를 같이 보여 준다.
- **등급 백테스트**: 저장된 일봉으로 워크포워드 검증을 요청마다 계산한다. 판정은 통계(IC, Newey-West t, 부트스트랩)로 하고, 구별되지 않으면 그렇다고 적는다. 분석 과정은 `docs/grade-backtest-analysis.md`.
- **1개월 예상 범위**: 과거 변동성으로 21거래일 뒤 종가의 50·80·95% 범위와 ±5%·±10% 움직임의 확률을 내고, 실적 발표가 그 안에 있으면 분포를 넓힌다. 범위가 실제로 맞았던 비율을 함께 적는다.
- **공시·실적 타임라인**: 국내는 OpenDART, 미국은 SEC EDGAR의 최근 3년 공시를 실적·정기·수시·지분으로 나눠 차트 위 점과 목록으로 보여 주고, 다음 실적 발표일을 추정한다.
- **공시 AI 요약**(선택): 하루 한 번 관심 종목의 새 공시를 DeepSeek이 종목마다 세 줄 이하로 요약해 종목 탭 'AI 요약' 카드에 원문 링크와 함께 보여 주고 아침 요약에도 붙인다. 공시의 날짜·유형·제목만 보내고 본문은 읽지 않으며, 틀릴 수 있다고 적는다. 하루 호출·토큰 한도가 있다.
- **실적 발표 후 주가 반응**: 그 타임라인의 지난 실적 발표(최근 12번)마다 발표 뒤 1·5·20거래일 주가 수익률과 지수(코스피·코스닥, S&P 500) 대비 차이, 평균·중앙값·오른 횟수를 보여 준다. 저장된 일봉(야후 수정 종가 우선)으로 계산한다.
- **실적 서프라이즈**: 미국 관심 종목의 분기마다 Alpha Vantage 애널리스트 평균 EPS 예상치와 실제 EPS의 % 차이를 보여 준다. 실제 값은 SEC EDGAR에 낸 GAAP 희석 EPS와 Alpha Vantage가 기록한 발표(조정) EPS 두 가지로 나란히 재고, 최근 2년의 상회·하회 횟수와 평균·중앙값을 낸다. 국내 종목은 분기 예상치 출처가 없어 다루지 않는다.
- **내부자·대주주 거래**: 관심 종목의 지난 1년 SEC Form 4와 DART 임원ㆍ주요주주 소유상황보고서·대량보유상황보고서를 읽어 누가(이름·직위) 언제 얼마에 몇 주를 사고팔았는지 저장하고, 장내 매매의 90일·1년 순매수(주식 수·금액)와 함께 보여 준다.
- **관심 종목 기간 수익률**: 1일부터 연초 이후까지 한 표로 비교한다.
- **관심 종목 히트맵**: 관심 종목만 칸 하나씩 1일·1주·1개월 등락률 색(오름 빨강, 내림 파랑, 움직임이 클수록 진하게)으로 칠해 국내·미국으로 나눠 보여 준다. 1일은 이미 받는 현재가, 1주·1개월은 기간 수익률 표와 같은 저장된 일봉으로 그려 새 요청이 없다.
- **관심 종목 상관·실효 분산**: 3개월·6개월·1년 동안의 일간 수익률 상관행렬과, 모든 종목을 같은 비중으로 담았을 때 실제로 몇 종목어치 분산인지(상관행렬 고유값으로 센 실효 종목 수, 같은 비중 환산 종목 수, 평균 상관, 첫 공통 요인의 몫)를 보여 준다. 저장된 일봉(야후 수정 종가 우선)으로 계산한다.
- **투자 가설**: 종목에 방향·목표가·기한·근거를 적으면 그때 가격을 고정하고, 이후 종가로 진행 중·달성·기한 만료를 판정한다(장중 고가·저가는 보지 않음, 분할 뒤에도 작성 시점 가격 기준으로 비교). 목표가와 기한은 고칠 수 없고 메모만 고친다.
- **가설 성적표**: 판정된 가설의 적중률, 방향을 반영한 평균 수익률과 같은 기간 지수(코스피·코스닥, S&P 500) 대비 차이를 전체·최근 10건·방향·기한·달마다 모아 보여 준다.
- **수급, 증권사 리포트, 재무 지표, 뉴스 제목, 종목 일정**(실적·배당·보호예수)과 **시장 일정**(FOMC, CPI, 옵션 만기).
- **시장 날씨와 보조 심리 지표**: 금리차·하이일드 스프레드·VIX·10년물로 위험 신호를 세고, 풋/콜 비율·VKOSPI 같은 참고 지표를 따로 보여 준다.
- **디스코드 아침 요약**: KRX 거래일 08:30에 관심 종목의 전일 등락·등급, 새 공시, 판정된 가설을 소유자의 디스코드 채널로 한 번 보낸다(봇 토큰으로 보내기만, `docs/discord-summary.md`).
- **가격·가설 알림**: 종목 화면에서 정한 가격에 시세가 닿거나 진행 중인 가설이 목표에 가까워지면 정규장 동안 같은 채널로 알린다. 닿을 때 한 번만 가고, 1% 넘게 되돌아간 뒤에야 다시 간다.
- **중요 공시 알림**: 관심 종목에 실적, 정기보고서, 주요사항보고서(유상증자 등), 주요 8-K 같은 중요한 DART·EDGAR 공시가 나오면 아침 요약을 기다리지 않고 10분 안팎에 같은 채널로 한 번 알린다. 그 공시는 다음 아침 요약에도 나온다.
- **속보 알림**: 이미 모으는 관심 종목 뉴스 제목 중 `[속보]`·`(1보)`·`<긴급>` 같은 표시가 있는 1시간 안의 기사를 5분 안팎에 같은 채널로 한 번 알린다(새 출처 없음, 기준은 `docs/discord-summary.md`).

설계 원칙 몇 가지: 미수집·빈 결과·실패를 서로 다른 상태로 보여 준다. 값이 없으면 이유를 적는다. 추정치에는 "예상"을 붙인다. 화면의 모든 숫자에 출처와 기준 시각을 단다.

## 구조

```mermaid
flowchart LR
  browser["브라우저<br/>React 화면 (같은 origin)"]
  dash["대시보드 서버<br/>(요약 카드)"]
  subgraph server["Go 서버: 실행 파일 하나, 루프백에서 대기"]
    auth["internal/auth<br/>Google 로그인, 세션, CSRF, 응답 보안 헤더"]
    api["internal/stocks<br/>/api/stocks/*, 등급, 백테스트, 예상 범위"]
    collect["수집기<br/>일봉, 컨센서스, 재무, 수급, 공시, 일정, 뉴스, 거시 지표"]
    live["실시간 허브<br/>웹소켓 하나를 SSE로 중계"]
  end
  db[("SQLite<br/>stocks.db와 일일 백업")]
  providers["토스증권, 한국투자증권, OpenDART, SEC EDGAR,<br/>공공데이터포털, Alpha Vantage, FRED, ECOS, FINRA, 야후(보조)"]
  discordch["디스코드 채널<br/>(아침 요약, 알림)"]

  browser -- "HTTPS (터널)" --> auth
  dash -- "GET /api/summary, Bearer 토큰" --> auth
  auth --> api
  api --> db
  api --> live
  collect --> db
  api -- "조회만" --> providers
  collect -- "조회만" --> providers
  live -- "조회만" --> providers
  api -- "보내기만, 봇 토큰" --> discordch
```

| 경로 | 맡은 일 |
|---|---|
| `cmd/server` | 실행 파일: 조립, 정적 파일, 일일 백업. `server backtest …`는 DB 파일로 백테스트만 돌리고, `server import …`는 대시보드 백업에서 주식 자료를 가져온다 |
| `internal/auth` | Google 로그인, 서버 세션, 허용 목록, CSRF·응답 보안 헤더, 요약 API의 토큰 검사 |
| `internal/stocks` | `/api/stocks/*`와 수집기(일봉, 컨센서스, 재무, 수급, 일정, 공시, 뉴스, 시장 날씨, 심리 지표), 등급·백테스트·범위 계산, 디스코드 아침 요약과 가격·가설·중요 공시·속보 알림, 공시 AI 요약 |
| `internal/discord` | 디스코드 채널 하나로 메시지 보내기(REST) |
| `internal/economy` | 한국은행 ECOS 조회 |
| `internal/store`, `internal/shared`, `internal/ratelimit` | SQLite 열기와 스키마, 공용 도우미, 요청 수 제한 |
| `web/` | Vite + React + TypeScript 화면. `src/stocks`에 화면·요청·타입·계산과 테스트 |
| `deploy/`, `scripts/deploy*.sh` | 운영 기계(문서의 `ser8`)용 설치 스크립트(root, 한 번), 대시보드 자료 가져오기와 전환 스크립트(root), systemd 유닛(서비스·터널), 환경 파일 틀, 배포 스크립트 |
| `docs/` | `design.md`(분리 설계와 로그인), `architecture.md`(모듈, 수집기, API, 환경변수, 시세 약관), `data-model.md`, `grade-backtest-analysis.md`, `migration-plan.md`(이전 순서와 공개 전 점검), `deploy.md`(설치·배포), `owner-checklist.md`(소유자가 할 일), `dashboard-cleanup.md`(대시보드 정리), `discord-summary.md`(디스코드 아침 요약과 그 체크리스트) |

기술 스택: Go 1.27(표준 `net/http`), SQLite(`modernc.org/sqlite`, cgo 없음), 웹소켓 클라이언트 `github.com/coder/websocket`, React 19, TypeScript, Vite, Vitest, Biome. 의존성은 이것뿐이다.

### 기술 선택과 이유

- **Go 표준 `net/http`, 프레임워크 없음.** 라우트가 서른 개 남짓이고 Go 1.22부터 표준 라우터가 메서드와 경로 값을 받는다. 직접 의존하는 모듈은 SQLite 드라이버와 웹소켓 클라이언트 둘이다.
- **SQLite, cgo 없는 드라이버.** 쓰는 사람이 한 명이고 쓰기는 대부분 수집기가 한다. `CGO_ENABLED=0`으로 정적 실행 파일 하나가 나오고, 배포는 실행 파일과 화면 디렉터리를 바꾸는 일이며, 백업은 `VACUUM INTO` 한 줄이다. 서버를 여러 대로 늘릴 수 없다는 것이 대가다.
- **로그인은 `internal/auth` 한 패키지에 직접 썼다.** 필요한 것은 "소유자의 Google 계정인가" 하나다. 인가 코드와 PKCE, 서버에 둔 세션, 출처 검사와 세션에 묶인 CSRF 토큰까지 500줄이 안 돼 전부 읽고 테스트할 수 있다(`docs/design.md` 4절에 선택마다 이유).
- **실시간 시세는 서버가 중계한다.** 서버가 증권사 웹소켓 연결 하나를 유지하고 브라우저에는 SSE로 나눠 준다. 키와 토큰이 브라우저로 가지 않고, 탭을 몇 개 열어도 상위 연결은 하나다.
- **개발용 코드는 빌드 태그로 뺀다.** 테스트 로그인과 예시 데이터는 `-tags dev`에서만 컴파일된다. 설정으로 켜는 길이 없고, CI가 배포용 실행 파일에 그 코드의 흔적이 없는지 확인한다.
- **화면은 React와 TypeScript뿐이다.** 차트(봉, 이동평균, 일목균형표, 예상 범위)는 SVG로 직접 그린다. 차트·UI 라이브러리를 쓰지 않아 CSP를 `default-src 'self'`로 둘 수 있다.
- **백테스트는 숫자보다 판정을 먼저 보여 준다.** 등급이 수익률을 가르는지를 순위 상관과 Newey-West t, 블록 부트스트랩으로 판정하고, 가르지 못하면 화면에 그렇게 적는다.

### 로그인과 요청 보호

- 전용 Google OAuth 클라이언트(인가 코드, state·PKCE). 범위는 `openid email`뿐이고 Google 토큰은 저장하지 않는다.
- 로그인하는 계정은 소유자(`STOCKS_OWNER_EMAIL`) 하나다. 요청마다 다시 확인하므로 주소를 바꾸면 이전 계정은 바로 접근을 잃는다.
- 세션은 서버에 있다(쿠키 값의 SHA-256만 저장). 쿠키는 `__Host-stocks_session`, `Secure`·`HttpOnly`·`SameSite=Lax`, 30일(쓰는 동안 연장, 최대 90일).
- 상태를 바꾸는 요청은 ① `Origin`이 `STOCKS_PUBLIC_URL`과 같거나 `Sec-Fetch-Site: same-origin`이고 ② 세션에 묶인 `X-CSRF-Token`이 맞아야 한다.
- 모든 응답에 CSP(`default-src 'self'`), `X-Frame-Options: DENY`, `nosniff`, `Referrer-Policy: no-referrer`, HSTS.
- 다른 서버가 읽는 경로는 `GET /api/summary` 하나다. 세션 대신 32자 이상의 Bearer 토큰으로 열리고(없으면 꺼져 있다), 그 토큰은 다른 경로를 열지 못한다.
- 증권사 키는 서버 환경변수로만 읽고 시세 조회에만 쓴다. 키·토큰·상위 응답 본문은 로그에 남기지 않는다.
- 운영은 `apps` 계정의 rootless Podman 컨테이너(`deploy/podman/stocks.container`)로 돈다(옮기는 절차: `docs/container-cutover.md`): 실행 파일과 화면만 든 distroless 이미지, 읽기 전용 루트에 `data/`만 쓰고, 권한 없이 메모리·프로세스 한도 안에서, 루프백 포트 하나로만 열린다. 사설 대역으로 나가는 연결은 apps 계정 전체에 거는 nftables 규칙이 막는다. 옮기기 전의 system 유닛(`deploy/stocks.service`)은 전용 계정으로 돌고 같은 대역을 커널에서 막았다.

이유와 대시보드와의 차이는 `docs/design.md` 4절에 있다.

## 로컬에서 돌리기 (예시 데이터)

Go 1.27 이상(`go.mod`의 버전보다 낮으면 `go` 명령이 맞는 도구를 알아서 받는다), Node 22.12 이상이 필요하다. 키는 하나도 필요 없다. 의존성을 받는 시간을 빼면 1분 안에 뜬다.

```sh
npm --prefix web ci
npm --prefix web run build
STOCKS_DEMO=1 go run -tags dev ./cmd/server
# http://localhost:8092/dev 에서 "Sign in as the dev account"
```

- `-tags dev` 빌드는 루프백 주소에서만 뜨고, Google 없이 들어가는 테스트 로그인(`/dev`)이 생긴다. 이 코드는 배포용 빌드에 컴파일되지 않는다.
- `STOCKS_DEMO=1`이면 같은 프로세스 안의 가짜 상위 서버와 미리 채운 표로 돈다. 어떤 제공자도 부르지 않고, DB는 임시 디렉터리에 매번 새로 만든다. 시작하고 몇 초 뒤 일봉 수집과 등급 계산이 끝난다.
- 세션 쿠키가 `Secure`라서 `http://localhost`에서 그것을 받는 브라우저(Chrome, Firefox)로 연다. Safari는 받지 않는다.
- 포트를 바꾸려면 `STOCKS_ADDR=127.0.0.1:<포트>`.
- 화면을 고치면서 볼 때는 `npm --prefix web run dev`를 같이 띄운다. `/api`를 `http://localhost:8092`로 넘긴다(`STOCKS_API_PROXY`로 바꿈). 로그인은 서버 주소의 `/dev`에서 하고(쿠키는 포트와 무관하게 `localhost`에 붙는다) 화면은 Vite 주소로 연다.

## 검증

```sh
test -z "$(gofmt -l .)" && go vet ./... && go vet -tags dev ./...
go test ./...
go test -tags dev ./cmd/... ./internal/auth/... ./internal/stocks/...
npm --prefix web run compile && npm --prefix web test && npm --prefix web run lint && npm --prefix web run build
node scripts/third-party-notices.mjs --check
```

CI(`.github/workflows/ci.yml`)가 같은 것을 돌리고, 배포용 실행 파일에 dev 코드가 없는지와 기록 전체에 비밀값이 없는지(gitleaks)도 확인한다. 테스트는 상위 API를 `httptest` 서버로 대신하며 네트워크를 쓰지 않는다. 가져오기·전환 스크립트는 가짜 `systemctl`과 임시 디렉터리로 돌려 본다.

## 실제 자료로 돌리기

`deploy/server.env.example`의 변수를 채워 배포용 빌드(`go build ./cmd/server`)를 띄운다. 필수는 `STOCKS_PUBLIC_URL`, `GOOGLE_CLIENT_ID`, `GOOGLE_CLIENT_SECRET`, `STOCKS_OWNER_EMAIL`이고, 제공자 키는 있는 만큼만 그 기능이 켜진다(없는 출처의 카드는 "설정되지 않음"으로 나온다). 변수 목록은 `docs/architecture.md` 4절, 운영 기계에 올리는 절차는 `docs/owner-checklist.md`와 `docs/deploy.md`. `server import …`는 대시보드 백업의 주식 자료를 새 DB로 옮긴다(`docs/migration-plan.md` 2절).

키는 각자 자기 이름으로 발급받아야 하고, 약관은 그 키로 받은 시세를 본인만 쓰게 한다(아래 '한계'와 '데이터 출처'). 그래서 이 코드를 공개 서비스로 열 수는 없다.

## 한계

- **시세 약관, 그래서 한 사람.** 토스증권과 한국투자증권의 Open API 약관은 시세를 본인만 쓰게 하고 제3자 제공·배포를 금지한다. 그래서 로그인하는 계정은 소유자 하나이고, 시세를 다른 사람에게 보여 주는 길은 두지 않았다. 여러 사람이 쓰게 하려면 정보이용 계약을 맺은 시세 출처가 필요하고, 그 계약은 법인을 대상으로 한다. 바꿀 곳과 약관 문언은 `docs/architecture.md` 5절(법률 자문 아님).
- **등급의 근거가 약하다.** 저장된 일봉으로 한 백테스트에서 등급은 국내에서는 양 끝 등급만 갈랐고 미국에서는 가르지 못했다(`docs/architecture.md` 2절, `docs/grade-backtest-analysis.md`). 지금 상장된 종목만 보므로 생존 편향이 있다. 컨센서스·재무·수급은 수집을 시작한 뒤의 기록만 있다.
- **한 대, 한 프로세스.** SQLite 파일 하나와 메모리 캐시를 쓴다. 수평 확장과 무중단 배포는 없다(배포는 서비스를 다시 시작한다).
- **상위 API에 묶여 있다.** 토스증권은 허용 IP를 등록한 곳에서만 받고, 무료 키의 호출 한도(Alpha Vantage 하루 한도, 한투 초당 호출 수) 안에서만 모은다. 미국 풋/콜 비율처럼 무료 출처가 없는 지표는 없다.
- **확인한 범위.** 테스트는 제공자를 흉내 낸 서버로 돈다. 실제 제공자 응답이 바뀌면 운영에서 처음 드러난다.
- 화면은 한국어뿐이다.

## 데이터 출처

모두 조회 전용이다. 키는 각자 발급받아 서버 환경변수에 둔다.

| 출처 | 쓰는 곳 | 키 |
|---|---|---|
| 토스증권 Open API | 현재가, 일봉·분봉, 국내 지수, 환율, 종목 목록, 실시간 체결 | `TOSS_CLIENT_ID`, `TOSS_CLIENT_SECRET` |
| 한국투자증권 Open API | 미국 지수, 국내 컨센서스(투자의견·목표주가·추정 EPS), 재무 지표, 수급·공매도·대차, 뉴스 제목, 코스피200 ATM 내재변동성 | `KIS_APP_KEY`, `KIS_APP_SECRET` |
| 금융감독원 OpenDART | 국내 공시 목록, 사업보고서 재무, 실적 발표일 추정, 임원·주요주주·대량보유 지분 공시 | `DART_API_KEY` |
| SEC EDGAR | 미국 공시, XBRL 재무, 실적 발표일 추정, 내부자 거래(Form 4) | 없음(연락처를 User-Agent로 보냄) |
| 공공데이터포털(금융위원회, 한국거래소 자료, 공공누리 제4유형) | 배당·보호예수, 코스피200 옵션 풋/콜, VKOSPI | `DATA_GO_KR_API_KEY` |
| Alpha Vantage | 미국 실적 발표일, EPS 추정치, 분기 EPS 예상치 | `ALPHAVANTAGE_API_KEY` |
| FRED(세인트루이스 연준) | 금리차, 하이일드 스프레드, VIX, 10년물, Cboe 변동성 지수 | `FRED_API_KEY` |
| 한국은행 ECOS | 기준금리·환율·물가·국고채, 원/달러 추이, 반도체 생산자물가 | `ECOS_API_KEY` |
| FINRA | 미국 일별 공매도 거래량 | 없음 |
| 야후 파이낸스(비공식 차트 API, 보조 출처) | 액면분할·병합과 배당 기록, 수정 종가를 담은 20년 일봉(가설 판정의 분할, 실적 반응과 관심 종목 상관의 수익률). 현재가·차트는 계속 토스이고, 막히면 건너뛴다 | 없음 |
| DeepSeek API(선택) | 관심 종목 새 공시의 세 줄 요약. 공시의 날짜·유형·제목과 회사 이름·종목 코드만 보낸다 | `STOCKS_DEEPSEEK_API_KEY` |

- This product uses the FRED® API but is not endorsed or certified by the Federal Reserve Bank of St. Louis.
- 토스증권과 한국투자증권의 Open API 약관은 시세를 본인만 쓰게 하고 제3자 제공·배포를 금지한다. 그래서 이 저장소의 화면과 테스트 자료에는 실제 시세가 없고, 서비스는 소유자 한 사람만 쓴다. 약관 문언과 출처별 검토는 `docs/architecture.md` 5절(법률 자문 아님).
- 토스·한투 밖의 출처(OpenDART, EDGAR, 공공데이터포털, Alpha Vantage, FRED, FINRA, ECOS, 야후 파이낸스, DeepSeek)의 이용 조건은 따로 확인하지 않았다. 쓰려는 사람이 각 출처의 조건을 확인해야 한다. 야후 차트 API는 공개 문서도 계약도 없는 비공식 경로라 소유자 혼자의 조사에만 쓴다.
- 화면의 등급, 예상 범위, 백테스트는 공개 자료로 만든 참고용 계산이며 투자 권유가 아니다.

## 라이선스

코드는 MIT(`LICENSE`). 가져다 쓴 Go 모듈·npm 패키지의 고지는 `THIRD_PARTY_NOTICES.txt`(배포 웹에는 `web/dist/THIRD_PARTY_NOTICES.txt`)에 있고, 의존성을 바꾸면 `node scripts/third-party-notices.mjs`로 다시 만든다. 라이선스는 코드에만 해당한다. 운영 서버가 받는 시세와 자료는 각 제공자의 약관을 따르며 이 저장소에 들어 있지 않다.
