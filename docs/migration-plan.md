# 다음 단계 계획: 배포, 데이터 이전, 대시보드 정리

이 저장소는 아직 배포하지 않았다. 이 문서는 운영으로 옮기는 순서와, 그중 소유자만 할 수 있는 일을 적는다. 여기 적힌 명령은 실행해 본 것이 아니라 계획이다(유닛 파일도 초안이다). 설계 배경은 `design.md`.

순서는 ① 빈 서비스 배포와 로그인 확인 → ② 데이터 복사와 검증 → ③ 키 전환 → ④ 대시보드에서 주식 제거 → ⑤ 공개다. ③ 전까지는 대시보드가 지금처럼 돌고, 어느 단계에서든 되돌릴 수 있다.

## 0. 소유자가 할 일

| 무엇 | 왜 소유자인가 | 언제 |
|---|---|---|
| Google OAuth 클라이언트 만들기: "웹 애플리케이션", 승인된 리디렉션 URI `https://stocks.eno74.party/api/auth/callback` 하나, 범위 `openid`·`email`. 대시보드 클라이언트와 **따로** | Google Cloud 콘솔 계정 | ① 전 |
| DNS·터널: 공개 호스트 이름 `stocks.eno74.party` → `http://127.0.0.1:8092` | Cloudflare 계정 | ① 전 |
| ser8에서 root 작업: `stocks` 계정 만들기, 유닛 설치, sudoers 한 줄 | sudo | ① |
| `server.env` 채우기: Google 클라이언트 값, 소유자 이메일 | 비밀값은 소유자만 옮긴다. 에이전트는 어느 `server.env`도 읽지 않는다 | ① |
| 대시보드 백업 파일을 가져오기 명령에 넘기기(2절) | 대시보드 DB에는 주식 밖의 개인 자료가 있다 | ② |
| 대시보드 `server.env`에서 `DASHBOARD_STOCKS_EMAIL`을 비우고 재시작, 증권사·공공 API 키 값을 stocks `server.env`로 옮기기 | 운영 서비스의 비밀값과 재시작 | ③ |
| 정할 것: 구성원(가족) 계정을 옮길지(`design.md` 8절, `architecture.md` 5절), 대시보드에 링크만 둘지 요약 API를 만들지(`design.md` 7절), 대시보드 DB의 주식 표와 거둬들인 표(봉인된 증권사 키 포함)를 언제 지울지, 저장소를 언제 공개할지 | 되돌리기 어렵거나 약관 판단이 드는 선택 | ②·④·⑤ 전 |

## 1. ser8 배포

harness study와 같은 모양이다: 전용 OS 계정, 자체 환경 파일, systemd 유닛, 루프백 포트, 터널. 포트는 `8092`(대시보드 `8090`, study `8091`, vaultwarden `8222`와 겹치지 않음).

### 1.1 계정과 디렉터리 (root)

```sh
sudo useradd --create-home --shell /bin/bash stocks
sudo -u stocks mkdir -p /home/stocks/stocks/data /home/stocks/stocks/web
sudo chmod 700 /home/stocks /home/stocks/stocks
```

`dashboard`·`study`·`contest` 계정과 홈·그룹을 같이 쓰지 않는다. 배포하는 쪽이 유닛을 다시 시작할 수 있게 이 한 줄만 허용한다(`sudo visudo -f /etc/sudoers.d/stocks`):

```
stocks ALL=(root) NOPASSWD: /usr/bin/systemctl restart stocks
```

### 1.2 환경 파일 (stocks)

```sh
sudo -u stocks cp deploy/server.env.example /home/stocks/stocks/server.env
sudo -u stocks chmod 600 /home/stocks/stocks/server.env
```

① 단계에서는 `STOCKS_PUBLIC_URL`, `GOOGLE_CLIENT_ID`, `GOOGLE_CLIENT_SECRET`, `STOCKS_OWNER_EMAIL`과 경로 세 줄만 채운다. **증권사·공공 API 키는 ③까지 비워 둔다**(3절의 토큰 충돌 때문). 키가 없으면 수집기는 돌지 않고 카드는 "설정되지 않음"으로 나온다.

### 1.3 유닛 (root)

```sh
sudo cp deploy/stocks.service /etc/systemd/system/stocks.service
sudo systemctl daemon-reload
sudo systemctl enable stocks
```

유닛은 다른 홈 디렉터리를 보이지 않게 하고, 자기 디렉터리는 읽기 전용에 `data/`만 쓰게 하며, 사설·tailnet 대역으로 나가는 패킷을 막는다(tailnet 주소에서 듣는 대시보드에 닿을 수 없다). 이 유닛은 띄워 본 적이 없다. 뜨지 않으면 `journalctl -u stocks -n 50`을 보고 격리 옵션을 아래에서부터 하나씩 빼 가며 원인을 찾는다. 서버는 순수 Go(cgo 없음)이고 자식 프로세스를 띄우지 않는다.

### 1.4 터널

서버는 `127.0.0.1:8092`에서만 듣는다. 대시보드처럼 tailnet 주소에 묶지 않는다.

- 권장: `stocks` 계정의 `systemctl --user` 서비스로 **별도 터널**을 만든다(대시보드 `cloudflared` 구성과 같은 방식, linger 켬). 대시보드의 터널·토큰과 섞이지 않는다.
- 대안: 대시보드 터널 `ser8-dashboard`에 공개 호스트 이름을 하나 더 건다. 동작은 같지만 이 서비스의 입구가 `dashboard` 계정의 프로세스가 된다.

Cloudflare Access는 쓰지 않는다(대시보드와 같음). 보호는 앱의 Google 로그인과 허용 목록이다. 서버는 `CF-Connecting-IP`를 루프백 연결에서만 믿는다.

SSE(`/api/stocks/live`)는 25초마다 heartbeat를 보낸다. 대시보드에서 Cloudflare 터널을 지나 쓰던 그대로다.

### 1.5 빌드와 올리기

배포 스크립트는 아직 없다. 다음 작업자가 `scripts/deploy.sh`(ser8에서 직접) 또는 대시보드의 `scripts/deploy.ps1`을 본뜬 것(Windows에서)을 만든다. 할 일은 같다:

1. 검증 전부 통과(README '검증').
2. `npm --prefix web ci && npm --prefix web run build`.
3. `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o stocks-linux-amd64 ./cmd/server`. **`-tags dev` 없이.** 스크립트는 실행 파일에 `api/dev/login`이나 `STOCKS_DEMO`가 들어 있으면 올리지 않고 멈춘다(CI와 같은 검사).
4. `stocks-linux-amd64.new`, `web/dist.new`로 올린 뒤 한 번에 교체 → `sudo -n systemctl restart stocks` → `systemctl is-active stocks`.

`server.env`와 `data/`는 건드리지 않는다. ser8에서 빌드·테스트할 때는 `guard`로 감싼다(운영 서비스와 같은 기계다).

### 1.6 ① 확인

- `systemctl is-active stocks`, `journalctl -u stocks -n 30`(키·이메일·토큰이 나오지 않아야 한다).
- `https://stocks.eno74.party`에서 Google 로그인 → 빈 관심 종목 화면. **실제 Google 로그인은 여기서 처음 확인된다.** 안 되면 리디렉션 URI가 글자 하나까지 같은지 먼저 본다.
- 허용 목록에 없는 Google 계정으로 로그인하면 "이 Google 계정은 이 서비스를 쓸 수 없습니다"가 나오는지.
- `curl -sI https://stocks.eno74.party/`의 CSP·HSTS 헤더, `curl -s -o /dev/null -w '%{http_code}' https://stocks.eno74.party/api/stocks/watchlist`가 401인지.
- 대시보드(`https://dash.eno74.party`)가 그대로 도는지. 이 단계는 대시보드를 건드리지 않는다.

## 2. 운영 데이터 이전 (복사 후 검증, 원본 유지)

### 2.1 무엇을 옮기나

| 표 | 처리 |
|---|---|
| `users` | 소유자(와 옮기기로 한 구성원) 행만. `id`·`google_sub`를 그대로 둔다: 계정별 표의 `user_id`가 맞고, 전용 클라이언트로 처음 로그인할 때 같은 `google_sub`로 이어진다 |
| `stock_watchlist`, `stock_grades`, `stock_grade_builds`, `stock_grade_archive` | 위 계정의 행만 |
| `stock_daily_candles`, `stock_event_fetches`, `stock_disclosure_fetches`, `market_series`, `market_sentiment`, `stock_consensus`, `stock_consensus_brokers`, `stock_consensus_changes`, `stock_fundamentals`, `stock_flows`, `stock_short_volume`, `stock_news` | 전부(계정과 무관한 시장 자료) |
| `sessions`, `google_tokens`, 메일·캘린더·할 일 등 대시보드의 다른 표 | 옮기지 않는다. 세션은 새로 로그인한다 |
| `stock_accounts`, `stock_trades`, `stock_rules`, `stock_broker_links` | 옮기지 않는다. 대시보드 DB에 그대로 둔다(0절의 결정 사항) |

다시 받을 수 없는 것은 컨센서스·재무·수급의 날짜별 스냅샷과 등급 기록이다(상위 API가 과거 값을 주지 않는다). 일봉·일정·공시·날씨는 새 서버가 다시 받을 수 있지만 같이 옮기는 편이 빠르고 등급이 끊기지 않는다.

### 2.2 방법

두 스키마의 주식 표 정의는 같다(열 이름·순서·제약을 바꾸지 않았다). ser8에 `sqlite3` 명령이 없으므로 가져오기는 서버 실행 파일의 하위 명령으로 만든다(다음 작업자, 테스트 포함):

```
stocks-linux-amd64 import -from <대시보드 백업 파일> -db <새 stocks.db> -accounts <이메일,...>
```

- 원본은 `mode=ro`로만 연다(`backtest` 명령과 같은 방식). 운영 중인 `dashboard.db`가 아니라 **대시보드가 매일 만드는 백업 파일**(`backups/dashboard-YYYYMMDD.db`, `VACUUM INTO`로 만든 일관된 사본)을 읽는다. 운영 DB와 `server.env`는 열지 않는다.
- 대상 DB가 비어 있을 때만 쓴다(`users`에 행이 있으면 멈춤). 한 트랜잭션으로 쓰고, 열 이름을 명시한 `INSERT … SELECT`로 표마다 복사한다.
- 끝나면 표별 행 수(원본에서 고른 수 = 대상에 들어간 수)와 표별 최신 날짜를 출력한다.
- 테스트: 대시보드 스키마 모양의 임시 DB(다른 표와 다른 계정의 행 포함)에서 가져와, 고른 계정의 행만 오고 다른 표는 건드리지 않으며 원본 파일이 바뀌지 않는지(해시 비교) 본다.

파일 권한 문제: 백업 파일은 `dashboard` 계정의 것이고 주식 밖의 자료(봉인된 Google·메일 토큰, 세션 해시)도 들어 있다. `stocks` 계정에 그 파일을 주지 않는다. 소유자가 sudo로 한 번 실행하고 결과만 넘긴다:

```sh
sudo install -d -m 700 /root/stocks-import
sudo cp /home/dashboard/<대시보드 디렉터리>/backups/dashboard-YYYYMMDD.db /root/stocks-import/
sudo /home/stocks/stocks/stocks-linux-amd64 import -from /root/stocks-import/dashboard-YYYYMMDD.db \
     -db /root/stocks-import/stocks.db -accounts <소유자 이메일>
# 2.3의 검증 뒤
sudo systemctl stop stocks
sudo install -o stocks -g stocks -m 600 /root/stocks-import/stocks.db /home/stocks/stocks/data/stocks.db
sudo rm -f /home/stocks/stocks/data/stocks.db-wal /home/stocks/stocks/data/stocks.db-shm
sudo systemctl start stocks
sudo rm -rf /root/stocks-import        # 사본 삭제. 원본 백업과 운영 DB는 그대로
```

### 2.3 검증

1. 가져오기 명령이 출력한 표별 행 수가 원본에서 고른 수와 같다.
2. 새 DB에서 `PRAGMA integrity_check`가 `ok`, `PRAGMA foreign_key_check`가 빈 결과(가져오기 명령이 끝에 실행해 출력).
3. 같은 계산을 양쪽에서 돌려 비교한다. 일봉만으로 정해지는 계산이라 결과가 글자 하나까지 같아야 한다:
   ```sh
   <실행 파일> backtest -db <대시보드 백업> -market KR -json > a.json
   <실행 파일> backtest -db <새 stocks.db>  -market KR -json > b.json
   cmp a.json b.json     # US도 같은 방법
   ```
4. 서비스를 다시 띄운 뒤 화면에서: 관심 종목 순서, 종목 하나의 등급 이력(6개월), 증권사 리포트 변화 기록, 수급 20일 합이 대시보드의 같은 화면과 같은지 눈으로 본다. 이때 키가 아직 없으므로 시세 칸은 "설정되지 않음"이고 저장된 자료만 보인다.
5. 로그인한 계정의 `id`가 가져온 `users.id`와 같은지(`/api/auth/me`). 다르면 `google_sub`가 이어지지 않은 것이므로 ③으로 가지 않는다.

되돌리기: 새 DB 파일을 지우고 서비스를 다시 시작하면 빈 상태다. 대시보드 쪽은 아무것도 바뀌지 않았다.

## 3. 키 전환 (③)

토스 Open API는 클라이언트마다 유효한 토큰이 하나다. 새 토큰을 받으면 앞의 토큰이 폐기되므로, 같은 키를 두 서버가 쓰면 서로의 호출을 계속 401로 만든다. 한투는 키당 초당 호출 수를 나눠 쓴다. 그래서 **대시보드의 주식을 끈 다음** 이 서비스에 키를 넣는다.

1. 장이 닫힌 시간(국내·미국 모두, 예: 토요일 낮)에 한다.
2. 그날 대시보드 백업으로 2절을 한 번 더 한다(①~② 사이에 쌓인 스냅샷을 놓치지 않게. 대상 DB는 비워서 다시).
3. 대시보드 `server.env`에서 `DASHBOARD_STOCKS_EMAIL`을 비우고 `sudo systemctl restart dashboard`. 대시보드의 `/api/stocks/*`는 403이 되고 수집기는 시작하지 않는다. 대시보드의 다른 기능은 그대로다. 주식 위젯은 "쓸 수 없습니다"로 나온다(④에서 링크로 바꾼다).
4. 증권사·공공 API 키 값을 stocks `server.env`에 옮기고 `sudo systemctl restart stocks`.
5. 확인: `journalctl -u stocks`에 `candles KR: N series, … 0 failed`와 `grades: 1 accounts, …`. 화면에서 시세·지수·실시간 표시. 토스가 403이면 허용 IP 문제다(같은 ser8이라 그대로일 것이다).

되돌리기: stocks `server.env`에서 키를 지우고 재시작, 대시보드 `server.env`에 `DASHBOARD_STOCKS_EMAIL`을 되돌리고 재시작. 대시보드 DB는 그동안 아무도 쓰지 않았으므로 그대로다. 전환 뒤 이 서비스에서 바꾼 관심 종목만 대시보드에 없다.

며칠 써 본 뒤(등급이 매일 쌓이는지, 백업 파일이 생기는지) ④로 간다.

## 4. 대시보드에서 제거할 것 (④, 대시보드 저장소의 PR 하나)

서버:

- `internal/stocks/` 전체와 `cmd/server/main.go`의 `stocks` 필드·`Register`·`New`·`Start`·`backtest` 하위 명령.
- `internal/store/store.go`의 주식 마이그레이션(`addConsensusReportDateColumn`, `widenGradeBasis`)과 그 테스트(`store_test.go`).
- `internal/store/schema.sql`의 주식 표 정의 16개(`stock_*`, `market_series`, `market_sentiment`)와 거둬들인 표 4개. 표 자체를 지울지는 소유자가 정한다: 정의만 빼면 기존 DB의 표는 남는다. 지운다면 `DROP TABLE` 마이그레이션을 넣고, 그 전에 대시보드 백업을 하나 따로 보관한다. 거둬들인 표(`stock_broker_links` 포함)를 지우면 `DASHBOARD_BROKER_KEY`도 `server.env`에서 뺀다.
- `internal/economy/`는 **남긴다**(대시보드의 경제 지표 위젯이 쓴다). `stocks` → `economy` 예외 문장만 문서에서 뺀다.
- `go.mod`에서 `github.com/coder/websocket`(토스 웹소켓만 썼다) → `go mod tidy`, `THIRD_PARTY_NOTICES.txt` 다시 생성.
- `cmd/server/accounts_test.go`의 주식 경로 검사, `internal/testutil`에서 주식 테스트만 쓰던 것.

웹:

- `web/src/stocks/` 전체, `web/src/widgets/StocksWidget.tsx`·`StockChange.tsx`, `widgets/registry.ts`의 `stocks` 줄, `dashboard/dashboard.css`의 주식 강조색 줄, `widgets/widgets.css`의 `.stock-*`·`.stocks-widget*` 규칙.
- `App.tsx`의 `stocks` 경로, `main.tsx`의 `stocks.css`, `lib/route.ts`의 `STOCKS_HASH`·`stocksViewOf`·`stocksHash`와 테스트, `lib/layoutConfig.ts`의 `stocksHome`·`stocksDetail`·`stocksSchedule`과 기본 배치의 `stocks` 위젯, `layout/LayoutPage.tsx`의 주식 미리보기.
- `lib/cache.ts`의 `stocks*` 캐시와 형식 검사 import, `lib/refresh.ts`의 `stocks*` 대상, `sources/server/index.ts`의 `refreshStocks*`, `bootstrap.ts`의 주식 주기 갱신, 해당 테스트(`cache.test.ts`, `sources/server/index.test.ts`, `portalTransition.test.ts`의 주식 부분).
- `lib/markets.ts`의 경제 지표 도우미는 남긴다(경제 위젯). `lib/model.ts`의 `EconomyIndicator`도 남긴다. `RatePoint`와 `getUsdKrwHistory`(`/api/economy/usdkrw`)는 주식 홈만 썼으므로 서버 경로와 함께 뺀다.
- 넣을 것: 주식 위젯 자리에 `https://stocks.eno74.party`로 가는 링크 카드(또는 링크 위젯의 바로가기 하나). 이미 저장된 배치의 `stocks` 위젯이 깨지지 않게 같은 타입 이름으로 링크 카드를 그린다. 브라우저에 남은 `dashboard:cache:stocks*` 키는 `isAccountCacheKey`가 이미 지운다(그 목록에서 이름은 빼지 않는다).

문서·설정:

- `README.md`의 주식 관련 데이터·기술 스택·배치 행, `docs/architecture.md`의 주식 절·API 행·환경변수 행·'주식 계정 설정'·시세 약관 검토, `docs/data-model.md`의 주식 표·캐시 키·타입, `docs/grade-backtest-analysis.md`(이 저장소로 옮겨 옴), `AGENTS.md`의 `stocks` 언급.
- `.env.example`과 운영 `server.env`에서 `DASHBOARD_STOCKS_EMAIL`, `DASHBOARD_STOCKS_MEMBERS`, `TOSS_*`, `KIS_*`, `ALPHAVANTAGE_API_KEY`, `DART_API_KEY`, `DATA_GO_KR_API_KEY`, `FRED_API_KEY`. `ECOS_API_KEY`는 남긴다(경제 위젯). 운영 파일은 소유자가 고친다.
- 대시보드 이슈 #104를 이 PR로 닫는다.

확인: 대시보드의 검증 전부, 배포 뒤 대시보드 화면에서 주식 위젯 자리의 링크, `/api/stocks/watchlist`가 404.

## 5. 공개 전 점검 (⑤)

- 전체 기록을 다시 검사한다: `gitleaks git .`(0건이어야 한다), 이메일·계좌번호 모양·IP·호스트 이름 검색(`design.md` 3절과 같은 항목). 분리 뒤에 쌓인 커밋이 대상이다.
- `docs/images/`의 화면이 예시 데이터인지(가상의 회사 이름, `demo@example.com`), 실제 시세·실제 계정이 없는지.
- 문서에 운영 경로·tailnet 주소·개인 메일이 없는지. 지금 문서에 있는 운영 정보는 공개 주소(`stocks.eno74.party`), 호스트 별명(`ser8`), 포트, 계정 이름뿐이다.
- GitHub 설정: secret scanning과 push protection 켜기, `main` 보호(PR·CI 통과 필수), Actions 권한 읽기 전용.
- 운영 서비스가 소유자 전용인지 다시 확인한다(허용 목록, 약관 검토). 저장소 공개는 코드 공개이고 서비스 공개가 아니다.

## 6. 이번 단계에서 확인한 것과 못 한 것

확인함(로컬, 예시 데이터):

- Go: `gofmt`, `go vet`(기본·`dev` 태그), `go test ./...`, `dev` 태그 테스트. 웹: `compile`, `test`, `lint`, `build`. 고지 파일 `--check`. 배포용 실행 파일에 dev 표식 없음.
- `STOCKS_DEMO=1` dev 빌드를 띄워 Chromium에서: 테스트 로그인 → 홈(날씨, 지수, 순위, 기간 수익률 표, 백테스트, 경제 지표, 일정, 뉴스, 심리 지표) → 종목(차트·예상 범위, 공시·실적 타임라인, 수급, 리포트, 뉴스, 등급) → 일정. 관심 종목 넣고 빼기(쓰기 요청이 CSRF 토큰으로 204, 토큰 없이는 403), 로그아웃 뒤 401. Vite 개발 서버 프록시 경유도 같은 쓰기 확인.

확인하지 못함:

- 실제 Google 로그인(전용 클라이언트가 없음). 테스트 서버로 흐름만 검증했다.
- 실제 제공자 호출과 실시간 체결 스트림(키를 읽지 않았다). 이 부분의 코드는 대시보드에서 옮긴 그대로이고 테스트도 같이 옮겼다.
- systemd 유닛, 터널, HTTPS에서의 쿠키·HSTS 동작. Safari(로컬 `http://localhost`에서는 `Secure` 쿠키를 받지 않아 볼 수 없었다. HTTPS 운영 주소에서는 해당 없음).
- 데이터 가져오기 명령(아직 없음).
