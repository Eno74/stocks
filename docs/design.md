# 설계 메모: 대시보드에서 주식 서비스 분리

대시보드(`Eno74/dashboard`)의 주식 기능을 이 저장소로 떼어 독립 서비스로 만든 첫 단계의 설계다(dashboard#104). 이 단계의 범위는 "이 저장소에서 서버와 화면이 혼자 빌드·테스트·실행되는 것"까지다. 운영 배포, 운영 데이터 이전, 대시보드에서 주식 코드를 빼는 일은 다음 단계이고 `migration-plan.md`에 적었다.

## 1. 정해져 있던 것

- 새 저장소로 분리한다. 옮기는 동안 비공개, 점검 뒤 공개한다.
- 대시보드와 프로세스, 데이터베이스, 비밀값을 같이 쓰지 않는다. 주소는 `stocks.eno74.party`로 예정한다.
- 대시보드에는 나중에 링크나 요약만 남긴다.
- 선례는 같은 기계에서 먼저 돌던 다른 서비스다: 전용 OS 계정, 자체 환경 파일, 자체 Google OAuth 클라이언트.

## 2. 무엇을 옮기고, 복제하고, 바꿨나

| 대시보드 | 이 저장소 | 처리 |
|---|---|---|
| `internal/stocks/` (수집기, `/api/stocks/*`, `backtest` 명령) | `internal/stocks/` | 기록과 함께 옮김. 환경변수 이름 둘과 SEC User-Agent 접두어만 바꿈 |
| `internal/economy/` (ECOS) | `internal/economy/` | 기록과 함께 옮김. 홈 탭의 경제 지표 카드와 보조 심리 지표가 쓴다 |
| `web/src/stocks/`, `web/src/widgets/StockChange.tsx` | `web/src/stocks/` | 기록과 함께 옮김. import 경로와 탭 해시만 바꿈 |
| `docs/grade-backtest-analysis.md`, `LICENSE` | 같은 경로 | 기록과 함께 옮김 |
| `internal/shared`, `internal/ratelimit` | 같은 경로 | 복제. `ratelimit`은 터널이 붙이는 `CF-Connecting-IP`를 루프백 연결에서만 믿게 바꿈(사설망 주소 상수 제거) |
| `internal/store` | `internal/store` | 새로 씀. 스키마는 `users`·`sessions`와 주식 테이블만. 대시보드의 옛 DB용 마이그레이션은 뺌(새 DB에서 시작) |
| `internal/auth` + `internal/oauth` + `cmd/server/origin.go` | `internal/auth` | 새로 씀(4절). 캘린더·메일용 refresh token 봉인은 필요 없어 없음 |
| `cmd/server/main.go`, `static.go`, `backup.go` | `cmd/server/` | `main.go`는 새로 씀, 나머지는 복제 |
| `web/src/lib/{api,cache,session,refresh,route,layoutConfig}.ts` | 같은 경로 | 주식이 쓰는 부분만 남겨 다시 씀 |
| `web/src/lib/{store,guards,useCached,usePointerDrag}.ts`, `layout/PageLayout`·`PageTabs`, `widgets/Card`·`CacheStatus`·`SaveStatus` | `web/src/lib`, `layout`, `ui` | 복제 |
| `web/src/layout/DivePage.tsx`, `web/src/space/*` (하늘 배경, 대시보드로 돌아가는 전환) | `web/src/layout/PageShell.tsx` | 대체. 전환 연출 없이 상단 막대와 본문만 |
| 대시보드 위젯 `StocksWidget`, 시작화면, 다른 기능 | 없음 | 옮기지 않음 |
| `stock_accounts`·`stock_trades`·`stock_rules`·`stock_broker_links` 테이블 | 없음 | 옮기지 않음. 2026-11-25에 기능을 거둬들인 뒤 보관만 하던 표이고, 보유 수량과 봉인된 증권사 키가 들어 있다. 원본은 대시보드 DB에 그대로 둔다 |

문서 `architecture.md`·`data-model.md`의 주식 부분은 대시보드 문서에서 옮겨 환경변수 이름만 고쳤다.

고친 버그 하나: `backtest` 명령의 `-db` 기본값이 `EnvOr`(HTTPS 주소 검사)로 `DASHBOARD_DB`를 읽어서 파일 경로는 항상 무시됐다. 여기서는 `STOCKS_DB`를 그대로 읽는다.

## 3. 기록 이전

- 대시보드 `main`의 `e2e91c8`(#105 수익률 표, #106 공시 타임라인 포함)을 GitHub에서 새로 복제해 복제본에서만 `git filter-repo`를 돌렸다. 대시보드 저장소와 원격은 건드리지 않았다.
- 남긴 경로: `internal/stocks/`, `internal/economy/`, `web/src/stocks/`, `docs/grade-backtest-analysis.md`, `LICENSE`, `web/src/widgets/StockChange.tsx`, 그리고 패키지로 옮기기 전 위치인 `cmd/server/stock*`·`market_*`·`economy*`, `web/src/lib/{consensus,flows,fundamentals,grades,marketSchedule,marketWeather,markets,sentiment,stockCandles,stockEvents,stockIndicators,stocks}*.ts`.
- 172개 커밋 중 이 경로를 건드린 56개가 남았다(2026-11-18 ~ 2026-11-29). 해시는 모두 새로 매겨졌다.
- 커밋 작성자 메일 주소는 개인 주소 대신 GitHub의 noreply 주소로 통일했다(`--mailmap`). 공개 저장소의 기록에 개인 메일을 새로 싣지 않기 위해서다.
- 올리기 전에 남은 기록 전체(커밋 56개, blob 542개)를 검사했다: gitleaks 8.21.2는 0건. 따로 돌린 검사에서 이메일은 `a@example.com` 같은 예시뿐, 계좌번호 모양은 테스트 자리표시자(`12345678-01`)뿐, 사설·tailnet IP와 호스트 이름은 없었고(`ser8`이라는 낱말만 분석 문서에 있음), 키·토큰 모양의 문자열은 API 경로와 XBRL 태그 이름뿐이었다. 지금은 없는 보유·매매 기록 기능의 옛 테스트도 지어낸 값(수량 1, 가격 100)만 쓴다.

## 4. 로그인

소유자 한 사람이 쓰는 서비스다. 대시보드의 로그인을 가져오지 않고 새로 썼다. 구현은 `internal/auth`, 계약은 `architecture.md` 3절이다.

| 항목 | 대시보드 | 이 서비스 | 이유 |
|---|---|---|---|
| Google 클라이언트 | 대시보드의 것 | 전용 클라이언트(`https://stocks.eno74.party/api/auth/callback` 하나) | 비밀값 분리. 한쪽이 새도 다른 쪽 로그인을 흉내 낼 수 없다 |
| 범위 | `openid email` + 캘린더 | `openid email`뿐, `access_type=offline` 없음 | 필요한 것은 "누구인가"뿐이다. Google 토큰을 받아도 저장하지 않으므로 봉인 키도 없다 |
| 허용 목록 | 새 계정을 만들 때만 확인 | 소유자 계정(`STOCKS_OWNER_EMAIL`) 하나. 로그인할 때와 **모든 요청에서** 확인 | 소유자 주소를 바꾸면 이전 계정이 세션 만료(최대 90일)까지 남지 않게 |
| redirect 주소·origin | `GOOGLE_REDIRECT_URL`, CSRF 검사는 요청의 `Host` 기준 | `STOCKS_PUBLIC_URL` 하나에서 둘 다 계산 | 터널이 넘겨주는 `Host`를 믿지 않는다 |
| 세션 | 서버 저장, 쿠키 값의 SHA-256만 보관, 30일(연장)·최대 90일 | 같음 | |
| 쿠키 | `__Host-` 접두어, `Secure`, `HttpOnly`, `SameSite=Lax`, `Path=/`, Domain 없음 | 같음(`__Host-stocks_session`, `__Host-stocks_oauth`) | `__Host-`는 `*.eno74.party`의 다른 사이트(대시보드 포함)가 이 쿠키를 심거나 읽지 못하게 한다 |
| 쓰기 요청 1 | `Origin`이 있으면 같아야 함. 없으면 쿠키가 있을 때만 `Sec-Fetch-Site` 요구 | `Origin`이 같거나, 없으면 `Sec-Fetch-Site: same-origin`. 둘 다 없으면 쿠키와 무관하게 거부 | 이 API에 쓰는 것은 이 페이지뿐이다 |
| 쓰기 요청 2 | 없음 | 세션에 묶인 CSRF 토큰(`X-CSRF-Token`, HMAC-SHA256(세션 값)) | 1이 뚫려도(브라우저 버그, 같은 사이트의 다른 출처) 세션 쿠키를 읽지 못하면 쓸 수 없다 |
| 응답 헤더 | `frame-ancestors 'none'`, `nosniff`, `Referrer-Policy: same-origin` | CSP `default-src 'self'`(인라인·외부 출처 없음), `X-Frame-Options: DENY`, `nosniff`, `Referrer-Policy: no-referrer`, `Cross-Origin-Opener-Policy: same-origin`, HSTS | 뉴스 제목·공시 이름 같은 상위 문자열이 화면에 나온다. 텍스트로만 그리지만 한 겹 더 막는다 |
| 로그인 요청 제한 | 클라이언트별 분당 20회 | 같음. `CF-Connecting-IP`는 루프백 연결에서만 믿음 | |

- `SameSite=Lax`인 이유: Google에서 돌아오는 콜백은 다른 사이트에서 시작한 이동이라 `Strict`면 state 쿠키가 실리지 않는다. 세션 쿠키도 `Lax`여야 대시보드의 링크로 들어왔을 때 로그인 상태로 열린다. `Lax`가 남기는 틈(최상위 GET 이동)은 GET이 상태를 바꾸지 않으므로 문제가 되지 않는다.
- 권한은 두 겹이다. `auth`가 소유자 계정인지 보고, `stocks`가 한 번 더 본다(옮겨 온 코드의 검사를 그대로 둠). 계정별 자료는 관심 종목(과 그것으로 매기는 등급)과 투자 가설이고 모든 SQL이 세션의 `user_id`로 한정한다.
- 로그아웃은 CSRF 토큰 없이 받는다. 위조돼도 로그아웃될 뿐이고 1의 출처 검사는 그대로 적용된다.
- 로그는 실패한 단계만 적는다. 이메일, 토큰, 상위 응답 본문은 남기지 않는다.
- 테스트 로그인(`/dev`, `POST /api/dev/login`)은 `-tags dev` 빌드에만 컴파일된다. 설정으로 켜는 길이 없고, dev 빌드는 루프백 주소에서만 뜨며, 터널이나 프록시를 거친 요청에는 답하지 않는다. CI가 배포용 실행 파일에 이 경로가 없는지 확인한다.
- 확인하지 못한 것: 실제 Google과의 로그인. 전용 OAuth 클라이언트가 아직 없어 Google을 흉내 낸 테스트 서버로만 흐름을 검증했다(`internal/auth/auth_test.go`).

## 5. 데이터베이스

- 전용 SQLite 파일(`STOCKS_DB`, 기본 `stocks.db`). 대시보드 DB를 열지 않는다.
- 스키마는 대시보드의 주식 테이블 정의를 그대로 가져왔다. 운영 데이터를 테이블째 복사할 수 있게 열 이름·순서·제약을 바꾸지 않았다.
- `users`의 식별자는 Google `sub`다. 전용 OAuth 클라이언트에서도 같은 Google 계정의 `sub`는 같으므로, 이전할 때 계정을 `sub`로 이어 붙일 수 있다(`migration-plan.md`).
- 일일 백업(`VACUUM INTO`, 최근 5개)은 대시보드와 같다.

## 6. 환경변수

증권사·공공 API 키는 이름을 그대로 둬서 값만 옮기면 된다. 서비스 설정만 `STOCKS_` 접두어로 바꿨다. 전체 목록은 `architecture.md` 4절과 `deploy/server.env.example`이다.

| 대시보드 | 이 서비스 | 메모 |
|---|---|---|
| `TOSS_CLIENT_ID`, `TOSS_CLIENT_SECRET`, `KIS_APP_KEY`, `KIS_APP_SECRET`, `DART_API_KEY`, `DATA_GO_KR_API_KEY`, `ALPHAVANTAGE_API_KEY`, `FRED_API_KEY`, `ECOS_API_KEY` | 같은 이름 | 값만 옮긴다 |
| `DASHBOARD_STOCKS_EMAIL` | `STOCKS_OWNER_EMAIL` | 같은 값 |
| `DASHBOARD_STOCKS_MEMBERS` | 없음 | 구성원 계정은 쓰지 않는다(8절) |
| `GOOGLE_CLIENT_ID`, `GOOGLE_CLIENT_SECRET` | 같은 이름, **다른 값** | 전용 클라이언트 |
| `GOOGLE_REDIRECT_URL` | `STOCKS_PUBLIC_URL` | origin만 적는다 |
| `DASHBOARD_DB`, `DASHBOARD_BACKUP_DIR`, `DASHBOARD_WEB_DIR` | `STOCKS_DB`, `STOCKS_BACKUP_DIR`, `STOCKS_WEB_DIR` | |
| (코드에 고정된 사설망 주소) | `STOCKS_ADDR`, 기본 `127.0.0.1:8092` | 터널만 닿는 루프백 |
| `DASHBOARD_STOCKS_SUMMARY_TOKEN`(전환 스위치 `DASHBOARD_STOCKS_URL`과 함께, dashboard #107) | `STOCKS_SUMMARY_TOKEN` | 요약 API의 Bearer 토큰, 양쪽에 같은 값(7절) |
| `DASHBOARD_TOKEN_KEY`, `DASHBOARD_ALLOWED_EMAILS`, `DASHBOARD_BROKER_KEY` | 없음 | 저장하는 토큰이 없고, 허용 목록은 `STOCKS_OWNER_EMAIL` 하나다 |

토스 Open API는 허용 IP를 등록한 곳에서만 받는다. 같은 ser8에서 나가므로 IP는 그대로지만, 토스는 새 토큰을 발급하면 앞의 토큰을 폐기한다. **같은 키로 대시보드와 이 서비스를 동시에 돌리면 서로의 토큰을 계속 무효로 만든다.** 전환할 때 대시보드의 주식 수집을 먼저 끈다(`migration-plan.md` 3절).

## 7. 대시보드와의 경계

- 코드: 서로 import하지 않는다. 공용 코드는 복제했고 이후 따로 바뀐다.
- 실행: 다른 OS 계정, 다른 systemd 유닛, 다른 환경 파일, 다른 DB, 다른 Google 클라이언트, 다른 쿠키 이름.
- 브라우저: 출처가 다르다(`dash.eno74.party` 대 `stocks.eno74.party`). 쿠키와 `localStorage`를 같이 쓰지 않는다. 이 서비스는 CORS 헤더를 내지 않으므로 대시보드 페이지의 스크립트가 이 API를 읽을 수 없다.
- 대시보드에 남길 것(2026-11-29 소유자 결정): 주식 위젯 자리에 `https://stocks.eno74.party`로 가는 링크와 요약 카드. 요약은 아래 API로 받는다. 정리 순서는 `dashboard-cleanup.md`.
- 요약 API(`internal/auth/summary.go`, `internal/stocks/summary.go`): 대시보드 **서버**가 이 서비스의 읽기 전용 엔드포인트 하나를 부른다. 브라우저끼리는 연결하지 않는다.

  ```
  GET /api/summary
  Authorization: Bearer <STOCKS_SUMMARY_TOKEN>   (양쪽 환경 파일에 같은 값, 서버는 SHA-256만 비교)

  200 { "asOf": "2026-11-27T06:30:00Z" | null,
        "weather": "clear" | "partly" | "rain" | null,
        "items": [ { "symbol": "…", "name": "…", "currency": "KRW" | "USD",
                     "price": 0 | null, "changeRate": 0 | null, "grade": -2..2 | null } ] }
  401 토큰 없음·불일치   429 분당 60회 초과   503 꺼짐(토큰 미설정·32자 미만, 또는 소유자 미설정)
  ```

  소유자의 관심 종목 순서대로 최대 20개. 계정을 고르는 인자는 없다(소유자 것만. DB에 다른 계정의 행이 있어도 섞이지 않는다). 쓰기 없음, 세션 쿠키와 무관, 이 경로 하나만 여는 토큰. 대시보드는 지금처럼 소유자 계정에만 보여 줘야 한다(시세를 다른 계정에 보여 주면 `architecture.md` 5절의 약관 문제가 그대로 생긴다).

  - **꺼진 상태가 기본이다.** `STOCKS_SUMMARY_TOKEN`이 없거나 앞뒤 공백을 뺀 길이가 32자 미만이면 어떤 `Authorization`에도 503 `summary not configured`로 답한다(이 저장소의 '미설정은 503' 규칙). 서버는 시작할 때 변수 이름만 적은 한 줄을 로그에 남긴다. 토큰은 `openssl rand -base64 48`(64자)로 만든다.
  - **인증.** `Authorization: Bearer <토큰>`만 본다(스킴은 대소문자 무시). 서버는 시작할 때 토큰의 SHA-256만 남기고, 받은 값의 SHA-256과 상수 시간으로 비교한다. 쿠키·`X-CSRF-Token`·쿼리 인자는 보지 않으므로 소유자의 세션으로도 열리지 않고, 다른 어느 경로도 이 토큰을 받지 않는다(Bearer를 보내도 401). 토큰과 `Authorization` 헤더는 로그에 남기지 않는다.
  - **제한.** 클라이언트 주소별 분당 60회, 넘으면 `Retry-After`와 함께 429. 토큰이 틀린 요청도 같은 창에서 센다(추측 횟수 제한). 모든 응답(401·429·503 포함)은 `Cache-Control: no-store`다.
  - **값.** `changeRate`는 **퍼센트**다(1.71 = +1.71%, `/api/stocks/quotes`와 같은 단위). 토스 키가 있으면 `price`·`changeRate`·`name`은 토스 현재가(직전 종가 대비)이고 `asOf`는 그 체결 시각이다. 키가 없거나 토스가 실패했거나 토스가 답하지 않은 종목은 저장된 일봉의 마지막 종가와 그 앞 종가 대비 등락률로 채우고, 그 종가의 시각은 그 날짜의 정규장 마감(국내 15:30 서울, 미국 16:00 뉴욕)으로 본다. `asOf`는 종목들의 시각 중 가장 늦은 것(UTC)이고 지금보다 뒤로는 적지 않는다(장중에 저장된 그날 봉). **모르는 값은 `null`이고 0으로 채우지 않는다**: 저장된 종가가 없으면 `price`·`changeRate`, 종가가 하루치뿐이면 `changeRate`, 소유자의 등급 행이 없으면 `grade`, 가격이 하나도 없으면 `asOf`. `name`은 토스가 알려 준 이름이고, 키가 없는 동안에는 저장된 종목 이름이 없어 `symbol`과 같다.
  - `weather`는 시장 날씨(`/api/stocks/market-weather`)의 `clear`·`partly-cloudy`·`rain`을 `clear`·`partly`·`rain`으로 옮긴 것이고, 신호가 다 모이지 않았으면 `null`이다. `grade`는 소유자 계정에 저장된 최신 등급이다.

## 8. 보수적으로 정한 것

- **계정은 소유자 하나(2026-11-30 결정).** 대시보드의 소유자·구성원 구분을 옮겨 왔다가 없앴다. 소유자 키로 받은 시세를 다른 사람에게 보여 주는 것은 약관의 제3자 제공이므로, 공개되는 코드가 그 길을 기본으로 제공하지 않게 했다. 이유와 정식 시세 출처로 바꿀 때 고칠 곳은 `architecture.md` 5절.
- **거둬들인 기능의 테이블은 옮기지 않는다.** 보유 수량과 봉인된 증권사 키는 공개될 서비스의 DB에 둘 이유가 없다.
- **실시간 화면·예시 화면에 실제 시세를 쓰지 않는다.** 저장소의 스크린샷과 테스트 자료는 `-tags dev` 빌드의 예시 데이터(가상의 회사와 지어낸 수치)로만 만든다. 시세 재배포 금지 조항 때문이다.
- **서비스 워커(오프라인 캐시)는 뺐다.** 시세 화면은 서버 없이 쓸모가 없고, 캐시된 옛 화면이 배포를 가리는 문제만 생긴다.

## 9. 예시 데이터(dev 빌드)

`STOCKS_DEMO=1`로 띄운 `-tags dev` 빌드는 어떤 제공자도 부르지 않는다.

- 같은 프로세스 안의 가짜 상위 서버가 토스(현재가·일봉·분봉·지수·환율·종목 목록), 한투 해외지수 차트, ECOS 두 호출을 흉내 낸다. 가격은 종목마다 씨앗이 고정된 랜덤 워크이고, 같은 시장의 종목·지수는 그 시장의 공통 충격을 종목마다 다른 비중으로 나눠 받아 함께 움직인다. 서버의 실제 토스·한투 클라이언트와 일봉 수집기, 등급 계산이 이 자료로 그대로 돈다.
- 나머지 수집기(일정, 공시, 컨센서스, 재무, 수급, 뉴스, 시장 날씨, 심리 지표)는 시작하지 않고 그 테이블을 한 번 채운다.
- 투자 가설 여섯 개(달성 둘, 기한 만료 하나, 진행 중 둘, 취소 하나)를 가짜 시세의 지난 종가로 적어 두고, 시작할 때의 일봉 수집이 실제 판정 코드로 판정한다.
- 관심 종목은 가상의 회사 12개다. 지어낸 공시와 수치에 실제 회사·증권사·언론사 이름을 붙이지 않는다. 종목 코드도 실제로 발급될 수 없는 형식이다: 국내는 `0DEMO1`처럼 두 번째 자리가 알파벳(거래소는 주권에 0~4, ETN에 5~8의 숫자를 쓴다), 미국은 `ACM1`처럼 숫자가 든 코드(미국 상장 주식 티커는 알파벳이다). 등급 비교군(실제 종목 코드 222개)은 순위 계산에만 쓰이고 이름 없이 가짜 시세를 받는다.
