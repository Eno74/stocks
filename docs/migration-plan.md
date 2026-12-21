# 다음 단계 계획: 배포, 데이터 이전, 대시보드 정리

> **2026-12-21부터 stocks는 tailnet 안에서만 열린다.** 공개 주소(`stocks.eno74.party`, Cloudflare 터널)와 Google 로그인은 없어졌다(`design.md` 4절, `container-cutover.md` 'tailnet'). 이 문서의 Google OAuth·터널·로그인·401 확인 단계는 그 전의 기록이다.

이 문서는 운영으로 옮기는 순서와 그 이유를 적는다. 소유자가 순서대로 따라 할 명령과 확인은 `owner-checklist.md`, 설치·배포·전환 스크립트는 `deploy.md`, 대시보드 정리는 `dashboard-cleanup.md`다. 설계 배경은 `design.md`.

2026-11-30 현재: ①과 ②는 끝났다. stocks는 ser8에서 돌고(`https://stocks.eno74.party`, 대시보드 터널에 경로를 더한 방식), 11-29자 대시보드 백업의 자료를 가져왔고, 요약 API가 배포돼 있다. 제공자 키와 요약 토큰은 아직 비어 있다. 대시보드에는 전환 스위치·링크·요약 카드(dashboard #107)가 배포돼 있고 스위치는 아직 꺼져 있다. 남은 것은 ③(명령 하나, `deploy/switch-over.sh`)부터다.

순서는 ① 빈 서비스 배포와 로그인 확인 → ② 데이터 복사와 검증 → ③ 키 전환 → ④ 대시보드에서 주식 제거 → ⑤ 공개다. ③ 전까지는 대시보드가 지금처럼 돌고, 어느 단계에서든 되돌릴 수 있다.

## 0. 소유자가 할 일

| 무엇 | 왜 소유자인가 | 언제 |
|---|---|---|
| Google OAuth 클라이언트 만들기: "웹 애플리케이션", 승인된 리디렉션 URI `https://stocks.eno74.party/api/auth/callback` 하나, 범위 `openid`·`email`. 대시보드 클라이언트와 **따로** | Google Cloud 콘솔 계정 | ① 전 |
| DNS·터널: 공개 호스트 이름 `stocks.eno74.party` → `http://127.0.0.1:8092`(대시보드 터널에 경로 추가, 1.4) | Cloudflare 계정 | ① |
| ser8에서 `sudo bash deploy/install-ser8.sh`(계정, 디렉터리, 유닛, sudoers 한 줄, 빈 `server.env`) | sudo | ① |
| `server.env` 채우기: Google 클라이언트 값, 소유자 이메일 | 비밀값은 소유자만 옮긴다. 에이전트는 어느 `server.env`도 읽지 않는다 | ① |
| 대시보드 백업 파일을 가져오기 명령에 넘기기(2절) | 대시보드 DB에는 주식 밖의 개인 자료가 있다 | ② |
| `sudo bash deploy/switch-over.sh`: 대시보드 `server.env`에 `DASHBOARD_STOCKS_URL`(전환 스위치)과 `DASHBOARD_STOCKS_SUMMARY_TOKEN`을 넣고 재시작, stocks `server.env`에 `STOCKS_SUMMARY_TOKEN`과 증권사·공공 API 키를 옮기고 재시작(3절) | 운영 서비스의 비밀값과 재시작. 에이전트는 어느 `server.env`도 읽지 않으므로 스크립트를 소유자가 돌린다 | ③ |
| 정할 것: 대시보드 DB의 주식 표와 거둬들인 표(봉인된 증권사 키 포함)를 언제 지울지, 저장소를 언제 공개할지 | 되돌리기 어렵거나 약관 판단이 드는 선택 | ④·⑤ 전 |

정한 것: 로그인하는 계정은 소유자 하나다(2026-11-30, 이유는 `architecture.md` 5절 '계정: 소유자 한 사람'). 대시보드에는 링크와 요약 카드를 남긴다(2026-11-29, `dashboard-cleanup.md`, 요약 API는 `design.md` 7절).

## 1. ser8 배포

같은 기계의 다른 서비스와 같은 모양이다: 전용 OS 계정, 자체 환경 파일, systemd 유닛, 루프백 포트, 터널. 포트는 `8092`(같은 기계의 다른 서비스와 겹치지 않음). 배치와 스크립트의 동작은 `deploy.md`.

### 1.1 설치 (root, `deploy/install-ser8.sh`)

한 번 돌리면 `stocks` 계정(그룹도 자기 것 하나), `/home/stocks/stocks`와 `data/`·`web/`(700), 배포 계정의 ssh 공개 키, 빈 `server.env`·`tunnel.env`(600, 없을 때만), `stocks.service`·`stocks-tunnel.service`, `/etc/sudoers.d/stocks`가 생긴다. sudoers는 이 한 줄이다:

```
stocks ALL=(root) NOPASSWD: /usr/bin/systemctl restart stocks
```

다른 서비스의 계정과 홈·그룹을 같이 쓰지 않는다. 다시 돌려도 같은 결과이고, 채운 `server.env`는 읽지도 덮어쓰지도 않는다. `--dry-run`은 명령만 보여 주고, `--undo`는 유닛과 sudoers를 지운다.

### 1.2 환경 파일

비밀이 아닌 설정(`STOCKS_PUBLIC_URL`, `STOCKS_ADDR`, DB·백업·화면 경로)은 유닛의 `Environment=`에 있다. `server.env`(`deploy/server.env.example`이 틀)에는 비밀값과 계정만 둔다. ① 단계에서는 `GOOGLE_CLIENT_ID`, `GOOGLE_CLIENT_SECRET`, `STOCKS_OWNER_EMAIL`만 채운다. **증권사·공공 API 키는 ③까지 비워 둔다**(3절의 토큰 충돌 때문). 키가 없으면 수집기는 돌지 않고 카드는 "설정되지 않음"으로 나온다.

### 1.3 유닛

유닛은 다른 홈 디렉터리를 보이지 않게 하고, 자기 디렉터리는 읽기 전용에 `data/`만 쓰게 하며, 사설·CGNAT 대역으로 나가는 패킷을 막는다(같은 기계와 내부망의 다른 서비스에 닿을 수 없다). 메모리(`MemoryHigh` 1.5G, `MemoryMax` 2G)와 작업 수(128)에 상한이 있다. 이 유닛은 띄워 본 적이 없다(`systemd-analyze verify`만 통과). 뜨지 않으면 `journalctl -u stocks -n 50`을 보고 격리 옵션을 아래에서부터 하나씩 빼 가며 원인을 찾는다. 서버는 순수 Go(cgo 없음)이고 자식 프로세스를 띄우지 않는다.

### 1.4 터널

서버는 `127.0.0.1:8092`에서만 듣는다. 다른 주소에는 묶지 않는다.

- 운영에서 쓴 방식(2026-11-30): 대시보드 터널에 공개 호스트 이름 `stocks.eno74.party` → `http://127.0.0.1:8092`를 하나 더 걸었다. ser8에서 할 일이 없는 대신 이 서비스의 입구가 `dashboard` 계정의 `cloudflared` 프로세스다.
- 선택: **전용 터널** `stocks-tunnel.service`(stocks 계정, 토큰은 `tunnel.env`). 대시보드의 터널·토큰과 섞이지 않는다. 설치 스크립트가 유닛을 깔아 두었고(꺼져 있다), 쓰려면 소유자가 Cloudflare에서 터널을 만들어 토큰을 넣고 켠 뒤 대시보드 터널의 경로를 지운다(`owner-checklist.md` 5단계).

Cloudflare Access는 쓰지 않는다(대시보드와 같음). 보호는 앱의 Google 로그인과 허용 목록이다. 서버는 `CF-Connecting-IP`를 루프백 연결에서만 믿는다.

SSE(`/api/stocks/live`)는 25초마다 heartbeat를 보낸다. 대시보드에서 Cloudflare 터널을 지나 쓰던 그대로다.

### 1.5 빌드와 올리기 (`scripts/deploy.sh`)

ser8에서 배포 계정으로 돌린다(sudo 없음, `stocks@localhost`로 ssh): 검증 전부 → 웹 빌드 → `-tags dev` 없는 Linux 빌드(dev 표식이 있으면 멈춤) → `.new`로 올리기 → 지금 버전을 `.prev`로 남기고 교체 → `sudo -n systemctl restart stocks` → 유닛이 `active`이고 `/api/auth/me`가 401인지 확인 → 실패하면 `.prev`로 되돌리고 다시 시작. `--rollback`은 직전 버전으로 돌아간다. `server.env`, `tunnel.env`, `data/`는 건드리지 않는다. 빌드·테스트는 `guard` 안에서 돈다(운영 서비스와 같은 기계다).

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
| `users` | `-accounts`로 고른 계정(소유자) 행만, `id`·`google_sub`·`email`·`created_at`. `id`·`google_sub`를 그대로 둔다: 계정별 표의 `user_id`가 맞고, 전용 클라이언트로 처음 로그인할 때 같은 `google_sub`로 이어진다 |
| `stock_watchlist`, `stock_grades`, `stock_grade_builds`, `stock_grade_archive` | 위 계정의 행만 |
| `stock_daily_candles`, `stock_event_fetches`, `stock_disclosure_fetches`, `market_series`, `market_sentiment`, `stock_consensus`, `stock_consensus_brokers`, `stock_consensus_changes`, `stock_fundamentals`, `stock_flows`, `stock_short_volume`, `stock_news` | 전부(계정과 무관한 시장 자료) |
| `sessions`, `google_tokens`, 메일·캘린더·할 일 등 대시보드의 다른 표 | 옮기지 않는다(읽지도 않는다). 세션은 새로 로그인한다 |
| `stock_accounts`, `stock_trades`, `stock_rules`, `stock_broker_links` | 옮기지 않는다(읽지도 않는다). 대시보드 DB에 그대로 둔다 |

다시 받을 수 없는 것은 컨센서스·재무·수급의 날짜별 스냅샷과 등급 기록이다(상위 API가 과거 값을 주지 않는다). 일봉·일정·공시·날씨는 새 서버가 다시 받을 수 있지만 같이 옮기는 편이 빠르고 등급이 끊기지 않는다.

#### 원본(옛 백업)에 표나 열이 없을 때

대시보드 백업은 하루 한 번(서버를 띄울 때와 그 뒤 24시간마다, 같은 날짜는 건너뛴다) 만들어지므로, 그 뒤에 배포된 표는 가장 최근 백업에도 없을 수 있다(2026-11-30: 11-29자 백업에 그날 저녁 dashboard#106의 `stock_disclosure_fetches`가 없어 가져오기가 멈췄다). 그래서 표를 두 가지로 나눈다(`internal/store/import.go`의 `optional`).

- **건너뜀**: 상위 API의 마지막 응답을 담아 두는 캐시뿐인 표. 원본에 표가 없거나 대상의 열 하나가 원본에 없으면 복사하지 않고 출력의 그 표 줄에 `skipped (not in source)`(열이면 `skipped (column … not in source)`)를 적는다. 대상에 있던 행은 그대로 둔다. 서비스가 처음 필요할 때 다시 받는다.
- **멈춤**: 그 밖의 모든 표. 원본에 표나 열이 없으면 지금처럼 표·열 이름을 대며 멈추고 아무것도 쓰지 않는다. 이 저장소에 남은 `internal/stocks` 이력(11-24 #66부터)에서는 가져오는 표에 열이 더해진 적이 없고 새 표만 생겼다(`stock_short_volume`·`stock_grade_archive` 11-25, `stock_disclosure_fetches` 11-29). 그보다 옛 백업은 대시보드 스키마를 이 저장소에서 볼 수 없어 확인하지 않았다.

| 표 | 없으면 | 근거 |
|---|---|---|
| `stock_event_fetches` | 건너뜀 | 출처·키마다 마지막 응답(`stock_events.go`). 수집기가 시작할 때와 매일 06:30, 요청이 오래된 자료를 볼 때 오래된 키를 다시 받는다. 없으면 그날 Alpha Vantage 호출 수를 적게 세는 것뿐이다 |
| `stock_disclosure_fetches` | 건너뜀 | 심볼마다 마지막 공시 목록(`stock_disclosures.go`). 1시간 지나면 다시 받고 60일 안 받으면 지운다. DART·EDGAR가 3년치를 매번 다시 주며, 복사본이 없는 심볼은 종목 화면을 열 때 받는다 |
| `market_series` | 건너뜀 | FRED 시계열의 마지막 응답(`market_weather.go`). 받을 때마다 약 400일 창 전체를 다시 받으며 시작할 때 받는다 |
| `users`, `stock_watchlist` | 멈춤 | 사용자 자료 |
| `stock_grades`, `stock_grade_builds`, `stock_grade_archive` | 멈춤 | 등급 기록. 그날의 입력으로 계산했고 `stock_grade_archive`는 옛 모형의 기록이라 다시 만들 수 없다 |
| `stock_daily_candles` | 멈춤 | 등급과 백테스트의 입력이고, 2.3의 백테스트 바이트 비교가 이 표로 옮긴 결과를 확인한다 |
| `stock_consensus`, `stock_consensus_brokers`, `stock_consensus_changes`, `stock_fundamentals` | 멈춤 | 날짜별 스냅샷. 상위 API가 과거 값을 주지 않는다 |
| `stock_flows`, `stock_short_volume` | 멈춤 | 등급의 수급 입력. 상위(한투, FINRA 파일)에서 다시 받을 수는 있지만 받는 동안 등급이 달라지고 늦게 정정된 값이 옮긴 값과 다를 수 있어 캐시로 보지 않는다 |
| `market_sentiment` | 멈춤 | 한투 ATM 내재 변동성 등은 그날 값만 준다 |
| `stock_news` | 멈춤 | 한투는 최근 제목 몇십 건만 준다 |

### 2.2 방법 (`import` 하위 명령)

두 스키마의 주식 표 정의는 같다(열 이름·순서·제약을 바꾸지 않았다). ser8에 `sqlite3` 명령이 없으므로 가져오기는 서버 실행 파일의 하위 명령이다(`internal/store/import.go`, 동작은 `deploy.md` '데이터 가져오기'):

```
stocks-linux-amd64 import -from <대시보드 백업 파일> -db <stocks.db> -accounts <이메일,...>
```

- 원본은 `mode=ro&immutable=1`로 `ATTACH`한다. 운영 중인 `dashboard.db`가 아니라 **대시보드가 매일 만드는 백업 파일**(`backups/dashboard-YYYYMMDD.db`, `VACUUM INTO`로 만든 일관된 사본)을 읽는다. 옆에 `-wal`이 있는 파일은 거부한다. 운영 DB와 `server.env`는 열지 않는다.
- 한 트랜잭션으로, 열 이름을 명시한 `INSERT … SELECT`로 표마다 복사한다. 기본 키가 같은 행은 원본 값으로 바꾸고 대상에만 있는 행은 남긴다. 고른 계정의 관심 종목은 원본 것으로 통째로 바꾼다. 그래서 다시 돌려도 중복이 생기지 않는다(3절에서 한 번 더 돌린다). 대상의 같은 `id`나 `google_sub`가 다른 계정이면 멈춘다.
- 끝나기 전에 원본에서 고른 행이 모두 대상에 그대로 있는지(`EXCEPT`)와 `foreign_key_check`를 보고, 아니면 되돌린다. 끝나면 표별 행 수(원본에서 고른 수, 대상의 수, 늘어난 수), 표별 최신 날짜, `integrity_check`를 출력한다. 이메일은 출력하지 않는다.
- 테스트(`internal/store/import_test.go`): 대시보드 모양의 임시 DB(다른 표, 거둬들인 표, 고르지 않은 계정의 행, 대시보드에만 있는 열 포함)를 `VACUUM INTO` 백업으로 만들어 가져온다. 고른 계정의 행만 오는지, 다른 표가 생기지 않는지, 원본 파일의 해시가 같고 옆에 파일이 생기지 않는지, 두 번째 실행이 아무것도 늘리지 않는지, 거부될 때 아무것도 쓰지 않는지 본다.

파일 권한 문제: 백업 파일은 `dashboard` 계정의 것이고 주식 밖의 개인 자료와 인증 정보도 들어 있다. `stocks` 계정에 그 파일을 주지 않는다. 소유자가 `sudo bash deploy/import-from-dashboard.sh`로 root 전용 임시 디렉터리에 복사해 새 파일로 가져오고, 2.3의 1~3을 스크립트가 검사한 뒤 서비스 자리에 놓는다(`owner-checklist.md` 7단계, 손으로 하는 절차는 `deploy.md` '손으로 가져오기'). ①에서 로그인해 생긴 계정 행은 이때 새 DB로 바뀌며 사라진다.

### 2.3 검증

1. 가져오기 명령이 출력한 표별 `source`와 `target`이 같다. `skipped (…)`인 표는 2.1의 '건너뜀' 캐시뿐이고 비교하지 않는다.
2. `integrity_check: ok`, `foreign_key_check: no rows`(명령이 끝에 출력).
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

`sudo bash deploy/switch-over.sh`가 아래 순서를 한 번에 한다(`owner-checklist.md` 9단계, 동작은 `deploy.md` '키 전환'). 장이 닫힌 시간에 하고, 정규장 중이면 스크립트가 멈춘다.

1. 요약 토큰이 없으면 만들어(`openssl rand -base64 48`) stocks의 `STOCKS_SUMMARY_TOKEN`과 대시보드의 `DASHBOARD_STOCKS_SUMMARY_TOKEN`에 같은 값으로 넣는다.
2. 대시보드 `server.env`에 `DASHBOARD_STOCKS_URL`을 넣고 재시작한다. `DASHBOARD_STOCKS_EMAIL`은 그대로 둔다(요약 카드를 볼 계정). 스위치가 켜진 대시보드는 `internal/stocks`를 만들지 않는다: 주식 수집·실시간이 없고 `/api/stocks/*`는 404다(로그인 없이 401이 404로 바뀌는 것으로 확인한다). 대시보드의 다른 기능은 그대로이고 주식 위젯 자리에는 요약 카드가 나온다.
3. 그 재시작 때 대시보드가 만든 백업으로 2절을 한 번 더 한다(②와 ③ 사이에 쌓인 스냅샷을 놓치지 않게). `import-from-dashboard.sh`가 그 백업으로 새 DB를 만들어 바꿔 놓으므로(앞의 DB는 옆에 남는다) 관심 종목은 대시보드 것이 되고 모두 다시 로그인한다. 대시보드는 그날 백업이 이미 있으면 시작할 때 새로 만들지 않으므로(`backup.go`), 스크립트는 재시작 전에 오늘 백업을 옆으로 옮겨 둔다. 운영 DB를 직접 읽는 방법(읽기 전용 온라인 백업)은 쓰지 않았다: 대시보드 말고는 아무도 `dashboard.db`를 열지 않는다는 원칙(2.2)을 지키고, 서버 실행 파일에 하위 명령을 더해 다시 배포할 필요도 없다.
4. 대시보드 `server.env`의 증권사·공공 API 키를 stocks `server.env`에 복사하고(이름이 같다, 표는 `deploy.md` '어느 키를 누가 쓰나') stocks를 재시작한다. 대시보드 쪽 키는 되돌리기용으로 남긴다(`ECOS_API_KEY`는 대시보드의 경제 지표 위젯이 계속 쓴다).
5. 확인: stocks가 응답하고, 토큰으로 `GET /api/summary`가 200이고, 로그에 토스·한투의 실패가 없는지. 몇 분 뒤 `journalctl -u stocks`에 `candles KR: N series, … 0 failed`와 `grades: N accounts, …`. 화면에서 시세·지수·실시간 표시. 토스가 403이면 허용 IP 문제다(같은 ser8이라 그대로일 것이다).

되돌리기(`sudo bash deploy/switch-over.sh --rollback`, 2 이후 실패하면 스크립트가 스스로 한다): stocks `server.env`에서 옮긴 키를 지우고 재시작한 다음, 대시보드 `server.env`에서 `DASHBOARD_STOCKS_URL`의 값을 지우고 재시작. 대시보드 DB의 주식 표는 그동안 아무도 쓰지 않았으므로 그대로다. 전환 뒤 이 서비스에서 바꾼 관심 종목과 그 사이 이 서비스만 모은 자료는 대시보드에 없다.

며칠 써 본 뒤(등급이 매일 쌓이는지, 백업 파일이 생기는지) ④로 간다.

## 4. 대시보드에서 제거할 것 (④)

`dashboard-cleanup.md`: 이미 들어간 것(전환 스위치·링크·요약 카드, dashboard #107), 지울 것 목록, 순서(키 전환 → 대시보드 PR 주식 코드 제거 → 표 삭제 → 환경 파일 정리)와 각 단계의 되돌리기.

## 5. 공개 전 점검 (⑤)

공개 직전에 아래를 다시 한다. 2026-11-30에 한 번 했고 결과는 그때의 PR에 있다(기록에서 지울 것은 없었다).

- 전체 기록 검사. 브랜치·태그뿐 아니라 PR이 남긴 참조까지 받아서 본다(`git fetch origin '+refs/pull/*/head:refs/remotes/pr/*'`). 공개하면 지운 브랜치의 커밋도 PR 참조로 남는다.
  - `gitleaks git . --log-opts=--all`이 0건. 테스트의 지어낸 키 값은 `.gitleaks.toml`에 그 문자열만 허용해 두었다. CI의 `Secrets` 작업이 같은 검사를 밀 때마다 돌린다.
  - 손으로 찾는 것: 이메일(예시 주소와 라이선스 고지의 저작자 주소만 있어야 한다), 계좌번호 모양, IP와 호스트 이름(사설·CGNAT 주소가 없어야 한다), `/home/…` 같은 운영 경로(무작위 접미사가 붙은 실제 디렉터리 이름이 없어야 한다), 키·토큰 모양의 긴 문자열, 커밋 작성자·커미터 메일(GitHub noreply 주소뿐이어야 한다)과 커밋 메시지.
- `docs/images/`의 모든 화면(기록에 있던 판 포함)이 예시 데이터인지: 가상의 회사 이름, 지어낸 수치, 실제 계정·실제 시세 없음. 화면을 고쳤으면 `STOCKS_DEMO=1` dev 빌드로 다시 찍는다.
- GitHub에 있는 글: PR·이슈의 본문과 댓글, 첨부 그림. 공개하면 같이 공개된다. Actions 실행 기록과 로그도 공개된다(시크릿을 쓰지 않으므로 로그에 값이 없어야 한다).
- 문서에 운영 경로·사설망 주소·개인 메일·다른 비공개 저장소 이름이 없는지. 지금 문서에 있는 운영 정보는 공개 주소(`stocks.eno74.party`, `dash.eno74.party`), 호스트 별명(`ser8`), 이 서비스의 루프백 포트, 계정 이름(`stocks`, `dashboard`), 설치 경로(`/home/stocks/stocks`)뿐이다. 같은 기계의 다른 서비스 이름·포트, 터널 이름, 개인사는 적지 않는다.
- 의존성: `govulncheck ./...`(Go 표준 라이브러리 포함)와 `npm --prefix web audit`가 0건.
- GitHub 설정: secret scanning과 push protection, Dependabot 알림, 비공개 취약점 제보 켜기. `main` 보호(PR·CI 통과 필수, 강제 푸시 금지). Actions는 읽기 전용 토큰(지금 그렇다), 포크 PR의 워크플로는 승인 뒤 실행.
- 운영 서비스가 소유자 계정 전용인지 다시 확인한다(`STOCKS_OWNER_EMAIL` 하나, `architecture.md` 5절의 약관 검토). 저장소 공개는 코드 공개이고 서비스 공개가 아니다.

## 6. 확인한 것과 못 한 것

분리 단계(로컬, 예시 데이터):

- Go: `gofmt`, `go vet`(기본·`dev` 태그), `go test ./...`, `dev` 태그 테스트. 웹: `compile`, `test`, `lint`, `build`. 고지 파일 `--check`. 배포용 실행 파일에 dev 표식 없음.
- `STOCKS_DEMO=1` dev 빌드를 띄워 Chromium에서: 테스트 로그인 → 홈·종목·일정 탭, 관심 종목 넣고 빼기(CSRF 토큰으로 204, 없이는 403), 로그아웃 뒤 401. Vite 개발 서버 프록시 경유도 같은 쓰기 확인.

배포 준비 단계(2026-11-29):

- 가져오기 명령: 대시보드 모양의 지어낸 DB로 테스트(2.2). 실제 대시보드 백업으로는 돌려 보지 않았다(소유자가 7단계에서 처음 돌린다). 대시보드 스키마는 이 저장소에 옮긴 정의와 같다는 전제이고, 다르면 명령이 표·열 이름을 대며 멈춘다.
- `deploy/import-from-dashboard.sh`(2026-11-30): shellcheck. 같은 지어낸 대시보드 DB를 가짜 `/home/dashboard/*/backups`에 두고 가짜 `systemctl`·응답으로 임시 디렉터리에서 돌린다(`cmd/server/import_script_test.go`): 성공(소유자 계정만 옮기고, `server.env`에 남은 `STOCKS_MEMBER_EMAILS` 줄은 읽지 않음), 다시 돌리기(앞 DB를 옆에 남김), 소유자 없음·백테스트 다름·행 수 다름(서비스를 건드리지 않음), 시작 뒤 응답 없음(앞 DB 복귀), `--dry-run`, 대시보드 디렉터리 여럿, `--from`. root로, 실제 ser8에서는 돌리지 않았다.
- 옛 백업(2026-11-30, ser8의 첫 실행이 `stock_disclosure_fetches`가 없는 11-29자 백업에서 멈춘 뒤): 그 표를 뺀 지어낸 DB로 가져오기 성공과 `skipped (not in source)` 표시, 스크립트 설치까지(`TestImportSkipsFetchCachesAnOlderBackupLacks`, `TestImportScriptInstallsABackupOlderThanAFetchCache`). 캐시의 열이 없는 경우는 건너뛰고, '멈춤' 표나 그 열이 없으면 멈추는지(`TestImportRefusesABackupWithoutData`). 실제 백업으로는 다시 돌려 보지 않았다.
- `deploy/install-ser8.sh`: shellcheck, `--dry-run`, `--undo --dry-run`, root 아닌 실행 거부, sudoers 줄의 `visudo -c`. root로 실행하지 않았다.
- `scripts/deploy.sh`·`deploy-remote.sh`: shellcheck. 교체·재시작·확인·되돌리기를 가짜 `systemctl`·`sudo`·`curl`로 임시 디렉터리에서 돌려 봤다(성공, 실패 후 이전 버전 복귀). 실제 ser8의 `stocks` 계정으로는 돌리지 않았다.
- 두 유닛: `systemd-analyze verify`(실행 파일이 아직 없다는 경고뿐).
- `deploy/switch-over.sh`(2026-11-30): shellcheck. 지어낸 두 `server.env`와 대시보드 백업, 두 서비스를 흉내 내는 가짜 `systemctl`(대시보드는 스위치가 있으면 주식을 끄고 오늘 백업이 없을 때만 새로 만든다)·`journalctl`·응답으로 임시 디렉터리에서 돌린다(`cmd/server/switch_script_test.go`): 전환과 다시 돌리기(변화 없음), stocks에 이미 있는 키, 대시보드 재시작 실패·stocks 재시작 실패 뒤의 되돌리기, `--rollback`과 다시 전환, `--dry-run`(파일 무변경), 장중 멈춤, 모든 실행에서 환경 파일의 값이 출력에 없는지. root로, 실제 ser8에서는 돌리지 않았다: 실제 대시보드가 재시작 뒤 백업을 만드는 데 걸리는 시간, 공개 주소로 묻는 404 확인, 실제 로그의 제공자 줄은 소유자의 첫 실행에서 처음 확인된다.

확인하지 못함(분리·배포 준비 단계에서. 그 뒤 소유자가 ser8에서 한 것은 맨 위의 '현재'):

- 실제 Google 로그인(전용 클라이언트가 없음). 테스트 서버로 흐름만 검증했다.
- 실제 제공자 호출과 실시간 체결 스트림(키를 읽지 않았다).
- ser8에서 유닛·터널을 실제로 띄우는 것, HTTPS에서의 쿠키·HSTS 동작, sshd가 `stocks@localhost`를 받는지.
