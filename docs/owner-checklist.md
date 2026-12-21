# 소유자 체크리스트: stocks를 ser8 운영에 올리기

> **2026-12-21부터 stocks는 tailnet 안에서만 열린다.** 공개 주소(`stocks.eno74.party`, Cloudflare 터널)와 Google 로그인은 없어졌다(`design.md` 4절, `container-cutover.md` 'tailnet'). 이 문서의 Google OAuth·터널·로그인·401 확인 단계는 그 전의 기록이다.

위에서부터 순서대로 한다. 각 단계는 **할 일 → 확인**이다. 확인이 맞지 않으면 다음 단계로 가지 않는다. 배경과 이유는 `migration-plan.md`, 설치·배포의 자세한 내용은 `deploy.md`, 대시보드 정리는 `dashboard-cleanup.md`.

- `<저장소>`는 ser8에 받아 둔 이 저장소(`git clone https://github.com/Eno74/stocks.git`)의 경로다.
- `<소유자 이메일>`은 실제 Google 계정 주소다. 이 문서·저장소·이슈에 실제 주소를 적지 않는다.
- 비밀값(Google 시크릿, 터널 토큰, 증권사·공공 API 키)은 `sudoedit`로 서버의 파일에만 넣는다. 채팅·커밋·스크린샷에 붙이지 않는다.
- 대시보드는 8단계까지 지금처럼 돈다. 그 전 어느 단계에서 멈춰도 대시보드는 영향이 없다. 9단계는 스크립트 하나이고 실패하면 스스로 되돌린다.

## 0. 이미 정한 것

- 로그인하는 계정은 소유자 하나다(2026-11-30). 시세를 다른 계정에 보여 주지 않는다: 이유는 `architecture.md` 5절 '계정: 소유자 한 사람'. 예전 틀의 `STOCKS_MEMBER_EMAILS` 줄이 `server.env`에 남아 있으면 지워도 된다(값이 있어도 서버는 시작하고 경고만 남긴다).
- 대시보드에는 링크와 요약 카드를 남긴다(`dashboard-cleanup.md`, 대시보드 쪽은 dashboard #107로 들어갔다). 요약 API(`GET /api/summary`, `design.md` 7절)는 `STOCKS_SUMMARY_TOKEN`을 넣어야 켜진다(9단계의 스크립트가 만들어 넣는다).
- 남은 결정: 대시보드 DB의 주식 표와 거둬들인 표를 언제 지울지(`dashboard-cleanup.md` 순서 3), 저장소를 언제 공개할지(`migration-plan.md` 5절).

## 1. Google OAuth 클라이언트 (브라우저)

1. <https://console.cloud.google.com/> → 위쪽 프로젝트 선택 → **새 프로젝트**(예: `stocks`). 대시보드 프로젝트를 같이 써도 되지만 클라이언트는 **따로** 만든다.
2. 왼쪽 메뉴 **API 및 서비스 → OAuth 동의 화면**(새 화면에서는 **Google 인증 플랫폼**). 처음이면 **시작하기**: 앱 이름 `stocks`, 지원 이메일, 대상 **외부**, 연락처 이메일.
3. **데이터 액세스**(범위): `openid`, `.../auth/userinfo.email`만. 다른 범위는 넣지 않는다.
4. **대상**: 게시 상태가 "테스트"이면 **테스트 사용자**에 소유자 Google 주소를 넣는다(넣지 않은 계정은 Google 단계에서 막힌다). 또는 **앱 게시**로 "프로덕션"으로 바꾼다. `openid`·`email`은 민감하지 않은 범위라 검증 심사 없이 게시되는 것으로 알고 있다 [추측, 화면 안내를 따른다].
5. **클라이언트 → 클라이언트 만들기**: 유형 **웹 애플리케이션**, 이름 `stocks`.
   - 승인된 JavaScript 원본: 비워 둔다.
   - **승인된 리디렉션 URI**: `https://stocks.eno74.party/api/auth/callback` 하나. 글자 하나까지(끝의 `/` 없음, `https`).
6. **만들기** → 클라이언트 ID와 클라이언트 보안 비밀번호가 나온다. 보안 비밀번호는 이 창에서만 다시 볼 수 있을 수 있으니 JSON을 내려받거나 4단계까지 창을 닫지 않는다.

확인: 클라이언트 목록에 `stocks`가 있고, 들어가 보면 리디렉션 URI가 위의 한 줄뿐이다.

## 2. ser8에 설치 (ser8, sudo)

```sh
cd <저장소> && git pull
ls ~/.ssh/id_ed25519.pub || ssh-keygen -t ed25519      # 배포하는 계정의 키가 없을 때만
bash deploy/install-ser8.sh --dry-run --ssh-key ~/.ssh/id_ed25519.pub   # 무엇을 할지 읽어 본다
sudo bash deploy/install-ser8.sh --ssh-key ~/.ssh/id_ed25519.pub
```

확인 (스크립트 끝의 `--- result`):

- `id stocks`가 나오고 그룹이 `stocks` 하나뿐이다(다른 서비스 계정의 그룹 없음).
- `drwx------ stocks:stocks`인 `/home/stocks/stocks`, `data`, `web`. `-rw------- stocks:stocks`인 `server.env`, `tunnel.env`. `-r--r----- root:root`인 `/etc/sudoers.d/stocks`.
- `stocks.service: enabled / inactive`(아직 실행 파일이 없다), `stocks-tunnel.service: disabled / inactive`(전용 터널을 쓸 때만 켠다, 5단계).
- `ssh stocks@localhost true`가 비밀번호 없이 끝난다. 안 되면 sshd 설정(`AllowUsers` 등)에 `stocks`를 더한다.
- `ssh stocks@localhost sudo -n systemctl restart stocks`가 비밀번호를 묻지 않는다(지금은 실행 파일이 없어 실패 메시지가 나와도 된다. "password is required"가 아니면 된다).

여러 번 돌려도 된다. 이미 채운 `server.env`는 덮어쓰지 않는다.

## 3. server.env 채우기 (ser8, sudo)

```sh
sudoedit /home/stocks/stocks/server.env
```

이번에 채우는 것은 셋뿐이다:

```
GOOGLE_CLIENT_ID=<1단계의 클라이언트 ID>
GOOGLE_CLIENT_SECRET=<1단계의 보안 비밀번호>
STOCKS_OWNER_EMAIL=<소유자 이메일>
```

- **증권사·공용 API 키(`TOSS_*`, `KIS_*`, `DART_API_KEY` 등)는 비워 둔다. 9단계의 스크립트가 옮긴다.** 같은 토스 키를 대시보드와 이 서비스가 같이 쓰면 새 토큰이 앞의 토큰을 폐기해서 두 서버가 서로 401을 만든다.
- `STOCKS_SUMMARY_TOKEN`(대시보드 요약 카드용)도 비워 둔다. 비어 있으면 `GET /api/summary`만 503으로 꺼져 있다. 9단계의 스크립트가 만들어 양쪽에 넣는다.
- `STOCKS_PUBLIC_URL`·`STOCKS_DB` 같은 경로·주소는 유닛에 있다. 이 파일에 넣지 않는다(빈 값으로 넣으면 유닛의 값을 덮어쓴다).

확인: `sudo stat -c '%A %U' /home/stocks/stocks/server.env` → `-rw------- stocks`. `sudoedit`가 권한을 그대로 둔다.

## 4. 첫 배포 (ser8, 배포 계정, sudo 없음)

```sh
cd <저장소>
scripts/deploy.sh
```

검증과 빌드에 몇 분 걸린다(`guard` 안에서). 끝에 `stocks is active and answering`과 `deployed <커밋> to stocks@localhost:/home/stocks/stocks`.

확인:

- `systemctl is-active stocks` → `active`.
- `sudo journalctl -u stocks -n 30`: `listening on 127.0.0.1:8092`. 키·이메일·토큰이 나오지 않는다. 제공자 키가 없다는 줄이 있어도 정상이다(9단계에서 넣는다).
- 실패하면 스크립트가 알려 준다. 첫 배포는 되돌아갈 버전이 없다. 대개 3단계의 Google 값이 비었거나 틀렸다(`missing GOOGLE_CLIENT_ID or GOOGLE_CLIENT_SECRET`). 유닛 격리 때문이면 `deploy.md` '설치'의 마지막 문단.

## 5. DNS와 터널 (Cloudflare, 브라우저)

운영에서 쓴 방식(2026-11-30): 대시보드 터널에 경로를 하나 더한다. ser8에서 할 일은 없다.

1. <https://one.dash.cloudflare.com/> → 계정 → **Networks → Tunnels** → 대시보드 터널 → **Public Hostname**(새 화면에서는 **Published application routes**) → 추가: 하위 도메인 `stocks`, 도메인 `eno74.party`, 경로 비움, 서비스 유형 **HTTP**, URL `127.0.0.1:8092`. 저장하면 DNS에 `stocks` CNAME이 저절로 생긴다.
2. Cloudflare Access 정책은 걸지 않는다(대시보드와 같음. 보호는 앱의 Google 로그인과 허용 목록).

이 방식에서는 stocks의 입구가 `dashboard` 계정의 `cloudflared` 프로세스다(대시보드 터널이 내려가면 stocks도 밖에서 안 보인다). 2단계가 깔아 둔 `stocks-tunnel.service`는 켜지 않는다.

선택: stocks 전용 터널(대시보드 터널·토큰과 섞이지 않게 하려면). Tunnels에서 **Create a tunnel** → **Cloudflared** → 이름은 알아볼 수 있는 것으로. 설치 안내 화면의 명령(`cloudflared service install eyJ...`)에서 **토큰(`eyJ`로 시작하는 긴 문자열)만** 복사하고 그 명령은 실행하지 않는다(root 서비스로 깔린다). ser8에서 `sudoedit /home/stocks/stocks/tunnel.env`에 `TUNNEL_TOKEN=<토큰>` 한 줄을 넣고 `sudo systemctl enable --now stocks-tunnel`, 그 터널의 Public Hostname에 위 1과 같은 줄을 넣은 다음 대시보드 터널의 `stocks` 줄을 지운다.

확인:

- Tunnels 목록에서 대시보드 터널이 **HEALTHY**이고 Public Hostname에 `stocks.eno74.party`가 있다(전용 터널이면 그 터널이 HEALTHY, ser8에서 `systemctl is-active stocks-tunnel` → `active`).
- `curl -s -o /dev/null -w '%{http_code}\n' https://stocks.eno74.party/api/stocks/watchlist` → `401`.
- `curl -sI https://stocks.eno74.party/ | grep -iE 'content-security-policy|strict-transport-security'` → 두 줄.

## 6. 로그인 확인 (브라우저)

1. `https://stocks.eno74.party` → Google 로그인(소유자 계정) → 빈 관심 종목 화면. **실제 Google 로그인은 여기서 처음 확인된다.** `redirect_uri_mismatch`가 나오면 1단계의 리디렉션 URI를 글자 하나까지 다시 본다.
2. 소유자가 아닌 Google 계정으로 로그인(다른 브라우저 프로필에서) → "이 Google 계정은 이 서비스를 쓸 수 없습니다".
3. `https://dash.eno74.party`가 그대로 돈다.

여기서 만든 계정 행은 7단계에서 새 DB로 바뀌며 사라진다. 7단계 뒤에 다시 로그인한다.

## 7. 대시보드 자료 가져오기 (ser8, sudo)

대시보드가 매일 만드는 백업 파일을 root만 볼 수 있는 임시 디렉터리에 복사해서 읽는다. 운영 중인 `dashboard.db`와 대시보드 `server.env`는 열지 않는다. 백업 파일에는 주식 밖의 개인 자료도 있으므로 `stocks` 계정에 주지 않는다. 가져올 계정은 3단계에 넣은 `STOCKS_OWNER_EMAIL` 하나다. 대시보드의 다른 계정 행은 가져오지 않는다.

```sh
cd <저장소> && git pull
sudo bash deploy/import-from-dashboard.sh --dry-run     # 어느 백업을 쓰고 무엇을 할지 읽어 본다
sudo bash deploy/import-from-dashboard.sh
```

스크립트가 하는 일(손으로 하는 같은 절차는 `deploy.md` '손으로 가져오기'): 가장 최근 `dashboard-YYYYMMDD.db`를 고른다(대시보드 디렉터리가 여럿이거나 백업이 없으면 멈춘다. 그때는 `--from <백업 파일>`) → 새 DB로 가져온다 → 표별 `source`·`target`, `foreign_key_check`, `integrity_check`를 보고 KR·US 백테스트를 백업과 새 DB에서 돌려 바이트 단위로 비교한다 → 하나라도 어긋나면 서비스를 건드리지 않고 멈춘다 → 맞으면 stocks를 멈추고, 지금 DB를 `data/stocks-before-import-<날짜-시각>.db`로 옆에 두고, 새 DB를 놓고 다시 시작한다. 시작한 서비스가 응답하지 않으면 옆에 둔 DB를 되돌려 놓는다. 임시 디렉터리는 끝나면(실패해도) 지운다.

확인 (스크립트의 출력):

- `backup: …/dashboard-YYYYMMDD.db`가 어제나 오늘 날짜다.
- `account: the owner`와 `accounts: 1 (user ids …)`. 소유자 계정이 대시보드에 없으면 멈춘다.
- `backtest KR: same`, `backtest US: same`, `stocks is active and answering`.
- `--- result`의 표별 행 수와 `newest daily candle`이 어제나 그 전 거래일이다.
- `skipped (not in source)`인 표가 있으면 백업이 그 캐시 표보다 옛것이라는 뜻이다(`stock_event_fetches`, `stock_disclosure_fetches`, `market_series`만 그럴 수 있다). stocks가 다시 받으므로 그대로 둔다. 다른 표가 없으면 스크립트가 멈춘다.

`stopped: …`로 끝나면 그 줄이 이유다. `nothing was installed`이면 stocks는 그대로다.

확인 (브라우저, 다시 로그인한 뒤. 새 DB에는 6단계의 세션이 없다):

- `https://stocks.eno74.party/api/auth/me`의 `id`가 출력의 `user ids` 값(소유자)과 같다. 다르면 Google 계정이 이어지지 않은 것이므로 9단계로 가지 않는다.
- 관심 종목 순서, 종목 하나의 등급 이력(6개월), 증권사 리포트 변화 기록, 수급 20일 합이 대시보드의 같은 화면과 같다. 키가 아직 없어 시세 칸은 "설정되지 않음"이고 저장된 자료만 보인다.

되돌리기: `sudo systemctl stop stocks`, `sudo mv /home/stocks/stocks/data/stocks-before-import-<날짜-시각>.db /home/stocks/stocks/data/stocks.db`(빈 상태로 가려면 대신 `sudo rm /home/stocks/stocks/data/stocks.db*`), `sudo systemctl start stocks`. 대시보드는 아무것도 바뀌지 않았다. 옆에 둔 DB는 스크립트가 지우지 않으므로 새 DB를 확인한 뒤 `sudo rm`으로 지운다.

## 8. 며칠 두고 보기

대시보드가 계속 주식을 모으는 동안 stocks는 저장된 자료만 보여 준다. 이 사이 stocks에서 관심 종목을 바꾸지 않는다(9단계의 다시 가져오기가 대시보드 것으로 바꾼다).

## 9. 키 전환 (ser8, sudo, 명령 하나)

대시보드의 주식을 끄고, 그 뒤의 자료를 가져오고, 제공자 키를 stocks로 옮긴다. 전제: 대시보드에 전환 스위치가 들어간 버전(dashboard #107)이, stocks에 요약 API가 들어간 버전이 배포돼 있다(2026-11-30 둘 다 배포됨). 국내·미국 정규장이 모두 닫힌 시간에 한다.

```sh
cd <저장소> && git pull
sudo bash deploy/switch-over.sh --dry-run    # 지금 상태와 할 일을 읽어 본다. 아무것도 바꾸지 않는다
sudo bash deploy/switch-over.sh              # 1~3분 [추측: 실제 자료로 재 보지 않았다]
```

스크립트가 하는 일(자세한 동작과 손으로 하는 같은 절차는 `deploy.md` '키 전환'):

1. 점검: 두 서비스가 `active`인지, 두 `server.env`가 있는지, 대시보드에 옮길 키가 있는지(이름만 본다), 두 사이트가 답하는지. 정규장(국내 09:00~15:30, 미국 09:30~16:00 뉴욕 시각, 월~금. 휴장일은 모른다) 중이면 멈춘다. 그래도 하려면 `--force`.
2. 요약 토큰: stocks에 `STOCKS_SUMMARY_TOKEN`이 없으면 `openssl rand -base64 48`로 만들어 stocks에는 그 이름으로, 대시보드에는 `DASHBOARD_STOCKS_SUMMARY_TOKEN`으로 같은 값을 넣는다.
3. 대시보드 주식 끄기: 대시보드 `server.env`에 `DASHBOARD_STOCKS_URL=https://stocks.eno74.party`를 넣고 재시작한다. `DASHBOARD_STOCKS_EMAIL`은 건드리지 않는다(요약 카드를 볼 계정). 로그인 없이 `https://dash.eno74.party/api/stocks/watchlist`가 404로 바뀌는 것(대시보드가 주식을 맡고 있으면 401)으로 확인한다. 이때부터 대시보드는 증권사 키를 쓰지 않는다.
4. 최신 자료: 3의 재시작 때 대시보드가 만든 백업(수집을 멈춘 뒤의 상태)을 7단계의 스크립트로 가져온다. 대시보드는 그날 백업이 이미 있으면 새로 만들지 않으므로, 오늘 백업이 있으면 재시작 전에 옆으로 옮겨 둔다(`dashboard-YYYYMMDD.db.before-switch-시각`). **모두 다시 로그인해야 한다.**
5. 제공자 키: 대시보드 `server.env`의 `TOSS_CLIENT_ID`, `TOSS_CLIENT_SECRET`, `KIS_APP_KEY`, `KIS_APP_SECRET`, `DART_API_KEY`, `DATA_GO_KR_API_KEY`, `ALPHAVANTAGE_API_KEY`, `FRED_API_KEY`, `ECOS_API_KEY`(양쪽 이름이 같다)를 stocks `server.env` 끝의 표시된 구역(`# >>> deploy/switch-over.sh` ~ `# <<< deploy/switch-over.sh`)에 복사한다. stocks에 이미 값이 있는 키는 그대로 둔다. 대시보드 쪽 키는 지우지 않는다(되돌리기용. 스위치가 켜져 있어 쓰지 않고, `ECOS_API_KEY`만 경제 지표 위젯이 계속 쓴다).
6. stocks 재시작과 확인: 응답하는지, 토큰으로 `GET /api/summary`가 200인지, 로그의 제공자 줄 요약(토스·한투가 켜졌는지, 실패한 호출 수와 HTTP 상태), 대시보드의 토큰으로 `https://stocks.eno74.party/api/summary`가 200인지.

3 이후 어디서든 실패하면 스크립트가 아래 '되돌리기'와 같은 일을 하고 실패로 끝난다(`rolled back: …`). 두 `server.env`는 처음 고치기 직전의 것이 같은 자리에 `server.env.before-switch-<날짜-시각>`(600)로 남는다. 키·토큰·이메일의 값은 화면에 나오지 않는다(키는 이름만).

확인 (스크립트의 출력):

- `--- 3`의 `its /api/stocks/* is gone (404)`, `--- 4`의 `backup: …/dashboard-<오늘>.db`와 `stocks is active and answering`, `--- 5`의 `copied into …: <키 이름들>`.
- `--- 6`의 `summary: 200 with the token, 401 without`와 `summary: the dashboard's token gets 200 …`.
- `log: toss is on, no failed call so far`, `log: kis is on, …`. `toss is off`·`kis is off`이면 그 키 쌍이 대시보드에도 없던 것이다. 실패한 호출에 `HTTP 403`이 있으면 토스 허용 IP 문제(같은 ser8이라 그대로일 것이다), `401`이 계속되면 다른 서버가 같은 키를 쓰고 있다.
- `in neither file: …`에 나온 키는 대시보드에도 없던 것이다. 그 출처의 카드는 "설정되지 않음"으로 남는다.
- 끝의 `--- result`에 남은 파일(두 `server.env`의 이전 사본, 옆으로 옮긴 오늘 백업)의 경로가 나온다. 전환을 확인한 뒤 `sudo rm`으로 지운다.

확인 (브라우저):

- `https://stocks.eno74.party`에 **다시 로그인** → 시세·지수·실시간 표시, 종목 화면의 컨센서스·수급·뉴스. 몇 분 뒤 `sudo journalctl -u stocks --since '-10 min'`에 `candles KR: N series, … 0 failed`와 `grades: N accounts, …`.
- `https://dash.eno74.party`: 다른 위젯은 그대로, 주식 위젯 자리에 요약 카드(소유자 계정에는 관심 종목의 현재가·등락률·등급, 다른 계정에는 링크만). 카드의 종목을 누르면 stocks의 그 종목 화면으로 간다. `#/stocks`로 시작하는 옛 주소도 stocks로 넘어간다.
- 다음 날 `sudo ls /home/stocks/stocks/data/backups/`에 `stocks-YYYYMMDD.db`가 생긴다.

다시 돌려도 된다: 이미 한 단계는 건너뛴다. 키를 옮긴 뒤(표시된 구역이 있으면)에는 자료를 다시 가져오지 않는다(stocks의 자료가 더 새것이다).

되돌리기:

```sh
sudo bash deploy/switch-over.sh --rollback
```

stocks `server.env`에서 스크립트가 넣은 구역을 지우고 stocks를 재시작한 **다음** 대시보드 `server.env`의 `DASHBOARD_STOCKS_URL` 값을 비우고 대시보드를 재시작한다(같은 토스 키를 둘이 쓰지 않게 이 순서다). 대시보드가 다시 주식을 모은다. 요약 토큰과 가져온 stocks DB는 그대로 둔다. 대시보드 DB는 그동안 주식 표를 아무도 쓰지 않았으므로 그대로다. 전환 뒤 stocks에서 바꾼 관심 종목과 그 사이 stocks만 모은 자료는 대시보드에 없다. 다시 전환하려면 스크립트를 한 번 더 돌린다(대시보드의 자료를 다시 가져온다).

## 10. 대시보드 정리

며칠 써 보고(등급이 매일 쌓이는지, 백업 파일이 생기는지) `dashboard-cleanup.md`의 순서로 한다. 링크와 요약 카드는 dashboard #107로 이미 들어갔으므로 남은 것은: 대시보드 PR(주식 코드 제거) → 표 삭제(선택) → 대시보드 `server.env`의 주식 키 지우기. `ECOS_API_KEY`, `DASHBOARD_STOCKS_EMAIL`, `DASHBOARD_STOCKS_URL`, `DASHBOARD_STOCKS_SUMMARY_TOKEN`은 남긴다. 9단계가 남긴 `server.env.before-switch-…` 사본과 옆으로 옮긴 백업도 이때까지는 지운다.

## 11. 디스코드 아침 요약과 알림 (선택)

KRX 거래일 아침 08:30에 디스코드 채널로 관심 종목·새 공시·가설 판정 요약을 받고, 정규장 동안 가격·가설 근접 알림을, 관심 종목의 중요한 공시나 속보가 나오면 바로 그 알림을 받으려면 `discord-summary.md`의 '소유자 체크리스트'를 따른다(봇 만들기, 서버에 초대, 채널 ID, `/home/apps/stocks/server.env`에 `STOCKS_DISCORD_BOT_TOKEN`·`STOCKS_DISCORD_CHANNEL_ID`). 알림에 새 환경변수는 없고, 가격과 가설 근접 거리는 웹(종목 탭 '가격 알림', 홈 '디스코드 알림')에서 정한다. 중요 공시 알림은 설정 없이 관심 종목에 대해 돌고, 국내 공시는 공시 타임라인과 같은 `DART_API_KEY`가 있어야 온다. 속보 알림도 설정 없이 관심 종목의 뉴스 제목에 대해 돌고, 뉴스 카드와 같은 `KIS_APP_KEY`·`KIS_APP_SECRET`이 있어야 온다. 언제 해도 되고 넣지 않으면 꺼진 채로 나머지는 그대로다.

## 12. 공시 AI 요약 (선택)

관심 종목(앞의 20개)에 새 공시가 나오면 다음 날 아침 08:00(서울)에 DeepSeek이 종목마다 세 줄 이하로 요약해 종목 탭 'AI 요약' 카드에 원문 링크와 함께 보여 주고, 디스코드가 켜져 있으면 아침 요약에도 붙인다(`architecture.md` 2절 '공시 AI 요약'). DeepSeek에는 공시의 날짜·유형·제목과 회사 이름·종목 코드만 가고, 계정·키·보유·가격은 가지 않는다. 언제 해도 되고 넣지 않으면 꺼진 채로 나머지는 그대로다.

1. 브라우저에서 <https://platform.deepseek.com> 로그인 → **API keys** → **Create new API key**(이름 예: `stocks-filings`). 이 기능 전용 키를 새로 만든다. 키는 그 화면에서 한 번만 보인다. 채팅·커밋·스크린샷에 붙이지 않는다.
2. 같은 곳 **Top up**에서 잔액을 넣는다(선불). 기본 한도(하루 20번, 100,000토큰)를 다 써도 `deepseek-flash` 가격표(2026-12)로 하루 0.1달러 안팎이다.
3. ser8에서 `sudoedit /home/apps/stocks/server.env` 끝에 더한다(**따옴표 없이**):

   ```
   STOCKS_DEEPSEEK_API_KEY=<1의 키>
   # 선택. 비우면 deepseek-flash, 하루 20번, 100000토큰
   STOCKS_DEEPSEEK_MODEL=
   STOCKS_DEEPSEEK_DAILY_CALLS=
   STOCKS_DEEPSEEK_DAILY_TOKENS=
   ```

4. `ssh apps@localhost systemctl --user restart stocks` 뒤 `ssh apps@localhost journalctl --user -u stocks -n 50 --no-pager | grep -i 'filing summaries'`. 확인: `stocks: AI filing summaries with DeepSeek deepseek-flash, at most 20 calls and 100000 tokens a day`. `… is not a positive whole number: AI filing summaries are off`가 나오면 한도 값을 고친다.
5. 그날 아직 돌지 않았으면 08:00이 지난 뒤(08:00 뒤에 다시 시작했으면 1분 안에) 하루 요약이 돈다. 지난 7일의 공시가 처음 한 번 요약되어 새 공시가 있던 종목의 종목 탭에 'AI 요약'이 생기고, 로그에 `filing digests: 2 written, 0 failed, 0 over the daily cap (2 calls, 1830 tokens)`처럼 남는다. `filing digests: deepseek: status 401`은 키가 틀렸거나 지워졌다는 뜻, `status 402`는 잔액이 없다는 뜻이다. 실패한 종목은 다음 날 다시 시도한다.

나가는 곳은 `api.deepseek.com`(공인 주소의 HTTPS) 하나다 [추측: apps 계정에서 연결해 보지는 않았다]. 끄려면 키 줄을 비우고 다시 시작한다(이미 쓴 요약은 카드에 남는다). 키 유출이 의심되면 플랫폼의 API keys에서 그 키를 지우고 새로 만든다.

## 13. 13F 기관 보유 (선택)

할 일은 없다. 홈 '13F 기관 보유' 카드는 키 없이 SEC에서 버크셔 해서웨이(CIK `1067983`)의 13F 보고를 읽는다(`architecture.md` 2절 '13F 기관 보유'). 다른 기관을 따르려면 SEC EDGAR 회사 검색(<https://www.sec.gov/edgar/search/>)에서 기관의 CIK를 찾아 `server.env` 끝에 쉼표로 나눠 적고(최대 10개) 서버를 다시 시작한다(12의 4와 같은 방법):

```
STOCKS_13F_MANAGERS=1067983,<다른 기관 CIK>
```

끄려면 `STOCKS_13F_MANAGERS=`처럼 빈 값으로 둔다(줄을 지우면 버크셔로 돌아간다). 첫 화면에서 읽는 동안은 카드가 '읽는 중'을 보이고 10초마다 다시 묻는다. 로그에 `STOCKS_13F_MANAGERS: 1 values skipped`가 나오면 CIK가 아닌 값이 섞인 것이다.

## 14. 자동투자 실주문 (켜지 않는다, 별도 단계)

운영의 자동투자는 `paper`(모의 체결)다. 실주문은 `trading.md` 12절 '켜기 전에 남은 것'을 정한 뒤 그 절의 절차로만 켠다. 켠 뒤 서버에 들어갈 수 없는데 멈춰야 하면: 토스 WTS의 설정 > Open API에서 키를 삭제하거나 허용 IP를 지우고(서버의 모든 토스 호출이 막힌다), 미체결 주문은 토스 앱에서 직접 취소한다.

## 15. tailnet으로 바꾸기 (2026-12-21)

stocks를 공개 주소에서 내리고 tailnet 안에서만 연다. 서버 쪽(컨테이너, 소켓, `STOCKS_TAILNET_LOGIN`)은 배포로 끝나 있다(`container-cutover.md` 'tailnet'). 소유자가 할 것:

1. **tailscale serve**(ser8, root 또는 tailscale operator, 한 번): `sudo tailscale serve --bg --https=10000 unix:/home/apps/stocks/run/stocks.sock`. 확인: `tailscale serve status`에 `:10000`이 보이고, tailnet 기기의 브라우저에서 `https://ser8.<tailnet>.ts.net:10000`이 로그인 없이 열린다.
2. **대시보드 링크와 요약 카드**: 대시보드 `server.env`의 `DASHBOARD_STOCKS_URL`을 `https://ser8.<tailnet>.ts.net:10000`으로 바꾸고 대시보드를 재시작한다. 확인: 대시보드의 주식 카드에 요약이 나오고 링크가 tailnet 주소로 간다.
3. **Cloudflare**(2를 한 뒤): 공개 주소에는 디스코드 명령 경로 하나만 남긴다(디스코드 개발자 포털의 Interactions Endpoint URL `https://stocks.eno74.party/api/discord/interactions`는 그대로 둔다). <https://one.dash.cloudflare.com/> → **Networks → Tunnels** → 대시보드 터널 → **Public Hostname**(Published application routes)의 `stocks.eno74.party` 줄 → **Edit** → **Path**에 `^/api/discord/interactions$`를 넣고 저장한다(서비스는 그대로 `http://127.0.0.1:8092`). DNS 레코드(`stocks` CNAME)는 지우지 않는다. 서버는 이미 터널이 넘긴 다른 경로에 404로 답하므로 이 단계는 한 겹 더 막는 것이다. 확인: `curl -s -o /dev/null -w '%{http_code}\n' https://stocks.eno74.party/`가 404, `-X POST https://stocks.eno74.party/api/discord/interactions`가 401(서명 없음), 디스코드에서 `/상태`가 답한다.
4. **Google OAuth 클라이언트**: Google Cloud 콘솔 → **API 및 서비스 → 사용자 인증 정보**에서 stocks 전용 "웹 애플리케이션" 클라이언트(리디렉션 URI `https://stocks.eno74.party/api/auth/callback`)를 삭제한다. 서버는 더 읽지 않는다. `server.env`의 `GOOGLE_CLIENT_ID`·`GOOGLE_CLIENT_SECRET` 줄은 지워도 된다(남아 있어도 읽지 않는다).

## 되돌리기 한눈에

| 어디까지 했나 | 되돌리는 법 |
|---|---|
| 2 설치 | `sudo bash deploy/install-ser8.sh --undo`(유닛·sudoers 삭제). 계정까지 지우려면 `sudo userdel -r stocks`(홈과 DB가 지워진다. 9단계 뒤라면 먼저 `data/backups`를 따로 둔다) |
| 4 배포 | `scripts/deploy.sh --rollback`(직전 버전). 서비스만 멈추려면 `sudo systemctl stop stocks` |
| 5 터널 | Cloudflare에서 `stocks.eno74.party` 공개 호스트 이름 삭제(전용 터널을 썼으면 `sudo systemctl disable --now stocks-tunnel`도) |
| 7 가져오기 | 7단계의 '되돌리기'(DB 파일 삭제) |
| 9 키 전환 | `sudo bash deploy/switch-over.sh --rollback` |
| 10 대시보드 정리 | `dashboard-cleanup.md`의 각 순서 |
