# 소유자 체크리스트: stocks를 ser8 운영에 올리기

위에서부터 순서대로 한다. 각 단계는 **할 일 → 확인**이다. 확인이 맞지 않으면 다음 단계로 가지 않는다. 배경과 이유는 `migration-plan.md`, 설치·배포의 자세한 내용은 `deploy.md`, 대시보드 정리는 `dashboard-cleanup.md`.

- `<저장소>`는 ser8에 받아 둔 이 저장소(`git clone https://github.com/Eno74/stocks.git`)의 경로다.
- `<소유자 이메일>`, `<구성원 이메일>`은 실제 Google 계정 주소다. 이 문서·저장소·이슈에 실제 주소를 적지 않는다.
- 비밀값(Google 시크릿, 터널 토큰, 증권사·공공 API 키)은 `sudoedit`로 서버의 파일에만 넣는다. 채팅·커밋·스크린샷에 붙이지 않는다.
- 대시보드는 7단계까지 지금처럼 돈다. 그 전 어느 단계에서 멈춰도 대시보드는 영향이 없다.

## 0. 이미 정한 것

- 가족 계정도 쓴다(`STOCKS_MEMBER_EMAILS`). 구성원에게 소유자 키로 받은 시세가 보이는 것은 증권사 약관상 문제가 될 수 있다: `architecture.md` 5절 '구성원 계정'을 먼저 읽는다. 줄이는 방법 중 하나를 고를 때까지는 그 위험을 알고 쓰는 것이다.
- 대시보드에는 링크와 요약 카드를 남긴다(`dashboard-cleanup.md`). 요약 API(`GET /api/summary`, `design.md` 7절)는 `STOCKS_SUMMARY_TOKEN`을 넣어야 켜진다(9단계의 0).
- 남은 결정: 대시보드 DB의 주식 표와 거둬들인 표를 언제 지울지(`dashboard-cleanup.md` 순서 4), 저장소를 언제 공개할지(`migration-plan.md` 5절).

## 1. Google OAuth 클라이언트 (브라우저)

1. <https://console.cloud.google.com/> → 위쪽 프로젝트 선택 → **새 프로젝트**(예: `stocks`). 대시보드 프로젝트를 같이 써도 되지만 클라이언트는 **따로** 만든다.
2. 왼쪽 메뉴 **API 및 서비스 → OAuth 동의 화면**(새 화면에서는 **Google 인증 플랫폼**). 처음이면 **시작하기**: 앱 이름 `stocks`, 지원 이메일, 대상 **외부**, 연락처 이메일.
3. **데이터 액세스**(범위): `openid`, `.../auth/userinfo.email`만. 다른 범위는 넣지 않는다.
4. **대상**: 게시 상태가 "테스트"이면 **테스트 사용자**에 소유자와 구성원 Google 주소를 모두 넣는다(넣지 않은 계정은 Google 단계에서 막힌다). 또는 **앱 게시**로 "프로덕션"으로 바꾼다. `openid`·`email`은 민감하지 않은 범위라 검증 심사 없이 게시되는 것으로 알고 있다 [추측, 화면 안내를 따른다].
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

- `id stocks`가 나오고 그룹이 `stocks` 하나뿐이다(`dashboard`·`study` 그룹 없음).
- `drwx------ stocks:stocks`인 `/home/stocks/stocks`, `data`, `web`. `-rw------- stocks:stocks`인 `server.env`, `tunnel.env`. `-r--r----- root:root`인 `/etc/sudoers.d/stocks`.
- `stocks.service: enabled / inactive`(아직 실행 파일이 없다), `stocks-tunnel.service: disabled / inactive`.
- `ssh stocks@localhost true`가 비밀번호 없이 끝난다. 안 되면 sshd 설정(`AllowUsers` 등)에 `stocks`를 더한다.
- `ssh stocks@localhost sudo -n systemctl restart stocks`가 비밀번호를 묻지 않는다(지금은 실행 파일이 없어 실패 메시지가 나와도 된다. "password is required"가 아니면 된다).

여러 번 돌려도 된다. 이미 채운 `server.env`는 덮어쓰지 않는다.

## 3. server.env 채우기 (ser8, sudo)

```sh
sudoedit /home/stocks/stocks/server.env
```

이번에 채우는 것은 넷뿐이다:

```
GOOGLE_CLIENT_ID=<1단계의 클라이언트 ID>
GOOGLE_CLIENT_SECRET=<1단계의 보안 비밀번호>
STOCKS_OWNER_EMAIL=<소유자 이메일>
STOCKS_MEMBER_EMAILS=<구성원 이메일>,<구성원 이메일>
```

- **증권사·공용 API 키(`TOSS_*`, `KIS_*`, `DART_API_KEY` 등)는 9단계까지 비워 둔다.** 같은 토스 키를 대시보드와 이 서비스가 같이 쓰면 새 토큰이 앞의 토큰을 폐기해서 두 서버가 서로 401을 만든다.
- `STOCKS_SUMMARY_TOKEN`(대시보드 요약 카드용)은 비워 둬도 된다. 비어 있으면 `GET /api/summary`만 503으로 꺼져 있다. 넣는 법은 9단계의 0.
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

## 5. DNS와 터널 (Cloudflare, 브라우저 + ser8)

권장: stocks 전용 터널(대시보드 터널·토큰과 섞이지 않음).

1. <https://one.dash.cloudflare.com/> → 계정 → **Networks → Tunnels → Create a tunnel** → **Cloudflared** → 이름 `ser8-stocks` → 저장.
2. 설치 안내 화면의 명령(`cloudflared service install eyJ...`)에서 **토큰(`eyJ`로 시작하는 긴 문자열)만** 복사한다. 그 명령은 ser8에서 실행하지 않는다(root 서비스로 깔린다). ser8에서:
   ```sh
   sudoedit /home/stocks/stocks/tunnel.env      # TUNNEL_TOKEN=<토큰> 한 줄
   sudo systemctl enable --now stocks-tunnel
   ```
3. 다음 화면 **Public Hostname**(새 화면에서는 **Published application routes**) → 추가: 하위 도메인 `stocks`, 도메인 `eno74.party`, 경로 비움, 서비스 유형 **HTTP**, URL `127.0.0.1:8092`. 저장하면 DNS에 `stocks` CNAME이 저절로 생긴다.
4. Cloudflare Access 정책은 걸지 않는다(대시보드와 같음. 보호는 앱의 Google 로그인과 허용 목록).

대안: 대시보드 터널 `ser8-dashboard`의 **Public Hostname**에 같은 줄(`stocks.eno74.party` → `http://127.0.0.1:8092`)을 더한다. ser8 작업은 없지만 입구가 `dashboard` 계정의 프로세스가 된다. 이 길을 쓰면 2단계의 `stocks-tunnel`은 켜지 않는다.

확인:

- Tunnels 목록에서 `ser8-stocks`가 **HEALTHY**. ser8에서 `systemctl is-active stocks-tunnel` → `active`.
- `curl -s -o /dev/null -w '%{http_code}\n' https://stocks.eno74.party/api/stocks/watchlist` → `401`.
- `curl -sI https://stocks.eno74.party/ | grep -iE 'content-security-policy|strict-transport-security'` → 두 줄.

## 6. 로그인 확인 (브라우저)

1. `https://stocks.eno74.party` → Google 로그인(소유자 계정) → 빈 관심 종목 화면. **실제 Google 로그인은 여기서 처음 확인된다.** `redirect_uri_mismatch`가 나오면 1단계의 리디렉션 URI를 글자 하나까지 다시 본다.
2. 구성원 계정으로도 한 번(다른 브라우저 프로필에서). 빈 화면이 나오면 된다.
3. 허용 목록에 없는 Google 계정으로 로그인 → "이 Google 계정은 이 서비스를 쓸 수 없습니다".
4. `https://dash.eno74.party`가 그대로 돈다.

여기서 만든 계정 행은 7단계에서 새 DB로 바뀌며 사라진다. 7단계 뒤에 다시 로그인한다.

## 7. 대시보드 자료 가져오기 (ser8, sudo)

대시보드가 매일 만드는 백업 파일을 root만 볼 수 있는 임시 디렉터리에 복사해서 읽는다. 운영 중인 `dashboard.db`와 대시보드 `server.env`는 열지 않는다. 백업 파일에는 주식 밖의 개인 자료도 있으므로 `stocks` 계정에 주지 않는다. 가져올 계정은 3단계에 넣은 `STOCKS_OWNER_EMAIL`·`STOCKS_MEMBER_EMAILS`다.

```sh
cd <저장소> && git pull
sudo bash deploy/import-from-dashboard.sh --dry-run     # 어느 백업을 쓰고 무엇을 할지 읽어 본다
sudo bash deploy/import-from-dashboard.sh
```

스크립트가 하는 일(손으로 하는 같은 절차는 `deploy.md` '손으로 가져오기'): 가장 최근 `dashboard-YYYYMMDD.db`를 고른다(대시보드 디렉터리가 여럿이거나 백업이 없으면 멈춘다. 그때는 `--from <백업 파일>`) → 새 DB로 가져온다 → 표별 `source`·`target`, `foreign_key_check`, `integrity_check`를 보고 KR·US 백테스트를 백업과 새 DB에서 돌려 바이트 단위로 비교한다 → 하나라도 어긋나면 서비스를 건드리지 않고 멈춘다 → 맞으면 stocks를 멈추고, 지금 DB를 `data/stocks-before-import-<날짜-시각>.db`로 옆에 두고, 새 DB를 놓고 다시 시작한다. 시작한 서비스가 응답하지 않으면 옆에 둔 DB를 되돌려 놓는다. 임시 디렉터리는 끝나면(실패해도) 지운다.

확인 (스크립트의 출력):

- `backup: …/dashboard-YYYYMMDD.db`가 어제나 오늘 날짜다.
- `accounts: N (user ids …)`. 대시보드에서 주식을 쓴 적이 없는 구성원은 `member account K is not in the backup: leaving it out`으로 빠지고 끝에 빠진 수가 나온다(처음 로그인할 때 새로 생긴다). 소유자 계정이 대시보드에 없으면 멈춘다.
- `backtest KR: same`, `backtest US: same`, `stocks is active and answering`.
- `--- result`의 표별 행 수와 `newest daily candle`이 어제나 그 전 거래일이다.
- `skipped (not in source)`인 표가 있으면 백업이 그 캐시 표보다 옛것이라는 뜻이다(`stock_event_fetches`, `stock_disclosure_fetches`, `market_series`만 그럴 수 있다). stocks가 다시 받으므로 그대로 둔다. 다른 표가 없으면 스크립트가 멈춘다.

`stopped: …`로 끝나면 그 줄이 이유다. `nothing was installed`이면 stocks는 그대로다.

확인 (브라우저, 다시 로그인한 뒤. 새 DB에는 6단계의 세션이 없다):

- `https://stocks.eno74.party/api/auth/me`의 `id`가 출력의 `user ids` 첫 값(소유자)과 같다. 다르면 Google 계정이 이어지지 않은 것이므로 9단계로 가지 않는다(구성원도 각자 확인).
- 관심 종목 순서, 종목 하나의 등급 이력(6개월), 증권사 리포트 변화 기록, 수급 20일 합이 대시보드의 같은 화면과 같다. 키가 아직 없어 시세 칸은 "설정되지 않음"이고 저장된 자료만 보인다.

되돌리기: `sudo systemctl stop stocks`, `sudo mv /home/stocks/stocks/data/stocks-before-import-<날짜-시각>.db /home/stocks/stocks/data/stocks.db`(빈 상태로 가려면 대신 `sudo rm /home/stocks/stocks/data/stocks.db*`), `sudo systemctl start stocks`. 대시보드는 아무것도 바뀌지 않았다. 옆에 둔 DB는 스크립트가 지우지 않으므로 새 DB를 확인한 뒤 `sudo rm`으로 지운다.

## 8. 며칠 두고 보기

대시보드가 계속 주식을 모으는 동안 stocks는 저장된 자료만 보여 준다. 이 사이 stocks에서 관심 종목을 바꾸지 않는다(9단계의 다시 가져오기가 대시보드 것으로 바꾼다).

## 9. 키 전환 (ser8, sudo, 장이 닫힌 시간)

국내·미국 장이 모두 닫힌 주말에 한다(예: 토요일에 1, 일요일에 2~4). 순서가 중요하다: **(요약 토큰을 넣고 →) 대시보드 주식을 끄고 → 그 뒤의 백업으로 마지막 자료를 가져오고 → 키를 옮긴다.** 1과 4 사이에는 어느 쪽도 시세를 모으지 않는다(요약 카드는 그동안 저장된 마지막 종가를 보여 준다).

0. 요약 토큰(한 번, 아무 때나 해도 된다. `GET /api/summary`가 들어간 버전이 배포돼 있어야 한다):
   ```sh
   openssl rand -base64 48                        # 64자 한 줄. 화면의 값을 복사한다
   sudoedit /home/stocks/stocks/server.env        # STOCKS_SUMMARY_TOKEN=<붙여넣기>  (따옴표·공백 없이)
   sudo systemctl restart stocks
   ```
   같은 값을 1에서 대시보드 환경 파일에도 넣는다. 값은 두 환경 파일에만 둔다(메모·채팅·스크린샷에 남기지 않는다. 잃어버리면 새로 만들어 양쪽에 다시 넣으면 된다).
   확인(값이 화면에 나오지 않는다): 토큰 없이는 `401`, 토큰으로는 `200`.
   ```sh
   curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1:8092/api/summary                 # 401 (503이면 값이 없거나 32자 미만)
   sudo sed -n 's/^STOCKS_SUMMARY_TOKEN=/Authorization: Bearer /p' /home/stocks/stocks/server.env \
     | curl -s -o /dev/null -w '%{http_code}\n' -H @- http://127.0.0.1:8092/api/summary       # 200
   ```
1. 대시보드 주식 끄기(대시보드에 전환 스위치가 들어간 버전이 배포돼 있어야 한다): `sudoedit <대시보드 server.env>`에서 `DASHBOARD_STOCKS_URL`에 `https://stocks.eno74.party`를, 요약 토큰 변수에 0의 값을 넣고 `sudo systemctl restart dashboard`. **`DASHBOARD_STOCKS_EMAIL`은 그대로 둔다**(요약 카드를 볼 계정을 정하는 데 계속 쓴다). 스위치가 켜지면 대시보드는 주식 수집·실시간 연결·주식 라우트를 아예 만들지 않는다. 변수의 정확한 이름과 값 형식: [대시보드 문서 참조].
   확인: `https://dash.eno74.party`의 다른 위젯은 그대로, 주식 위젯 자리에는 stocks로 가는 링크와 요약 카드(소유자 계정에만). 대시보드 로그에 주식 수집 줄이 더 나오지 않는다.
2. 1을 하고 나서 생긴 대시보드 백업으로 마지막 가져오기(7단계 이후 쌓인 스냅샷). 대시보드는 시작할 때와 그 뒤 24시간마다 백업하고 그날 백업이 이미 있으면 건너뛰므로, 1의 재시작으로는 새 백업이 생기지 않을 수 있다. 1에서 24시간쯤 지나 다음 날짜의 `dashboard-YYYYMMDD.db`가 생긴 뒤에 7단계와 같은 명령을 다시 돌린다:
   ```sh
   sudo bash deploy/import-from-dashboard.sh --dry-run    # backup: 의 날짜가 1을 한 날보다 뒤인지 본다
   sudo bash deploy/import-from-dashboard.sh
   ```
   그 백업으로 DB를 새로 만들어 바꿔 놓는다(7단계의 DB는 `stocks-before-import-…`로 옆에 남는다). 다시 로그인해야 한다. 7단계 뒤 stocks에서만 생긴 것(대시보드에 없던 구성원의 계정 행 등)은 새 DB에 없고 다음 로그인 때 다시 생긴다.
   확인: `stocks is active and answering`, `newest daily candle`이 마지막 거래일.
3. 키 옮기기: 대시보드 `server.env`의 `TOSS_CLIENT_ID`, `TOSS_CLIENT_SECRET`, `KIS_APP_KEY`, `KIS_APP_SECRET`, `DART_API_KEY`, `DATA_GO_KR_API_KEY`, `ALPHAVANTAGE_API_KEY`, `FRED_API_KEY`, `ECOS_API_KEY` 값을 `sudoedit /home/stocks/stocks/server.env`의 같은 이름에 옮긴다. 대시보드 쪽 값은 아직 지우지 않는다(되돌리기용, 대시보드는 1에서 스위치를 켰으므로 쓰지 않는다). `ECOS_API_KEY`는 대시보드 경제 위젯도 쓰므로 양쪽에 둔다.
4. `sudo systemctl restart stocks`.

확인:

- `sudo journalctl -u stocks --since '-10 min'`에 `candles KR: N series, … 0 failed`와 `grades: N accounts, …`(수집이 한 바퀴 돈 뒤). 토스 403이면 허용 IP 문제다(같은 ser8이라 그대로일 것이다). 401이 계속되면 대시보드가 아직 같은 키를 쓰고 있다: 1을 다시 본다(`DASHBOARD_STOCKS_URL`이 비어 있지 않은지, 재시작했는지).
- 화면에서 시세·지수·실시간 표시, 종목 화면의 컨센서스·수급·뉴스.
- 다음 날 `sudo ls /home/stocks/stocks/data/backups/`에 `stocks-YYYYMMDD.db`가 생긴다.

되돌리기(9단계 전체): `sudoedit /home/stocks/stocks/server.env`에서 키 값을 지우고 `sudo systemctl restart stocks`, 대시보드 `server.env`에서 `DASHBOARD_STOCKS_URL`의 값을 지우고 `sudo systemctl restart dashboard`(`DASHBOARD_STOCKS_EMAIL`은 건드린 적이 없으므로 그대로다. 대시보드가 다시 주식을 모은다. 요약 토큰은 남겨 둬도 된다). **stocks의 키를 먼저 지운 뒤에** 한다(같은 토스 키를 둘이 쓰지 않게). 대시보드 DB는 그동안 아무도 쓰지 않았으므로 그대로다. 전환 뒤 stocks에서 바꾼 관심 종목만 대시보드에 없다.

## 10. 대시보드 정리

며칠 써 보고(등급이 매일 쌓이는지, 백업 파일이 생기는지) `dashboard-cleanup.md`의 순서로 한다: 대시보드 PR ①(주식 코드 제거 + 링크 카드) → 대시보드 PR ②(요약 카드, stocks 요약 API는 9단계의 0에서 켰다) → 표 삭제(선택) → 대시보드 `server.env`의 주식 키 지우기(`ECOS_API_KEY`는 남김).

## 되돌리기 한눈에

| 어디까지 했나 | 되돌리는 법 |
|---|---|
| 2 설치 | `sudo bash deploy/install-ser8.sh --undo`(유닛·sudoers 삭제). 계정까지 지우려면 `sudo userdel -r stocks`(홈과 DB가 지워진다. 9단계 뒤라면 먼저 `data/backups`를 따로 둔다) |
| 4 배포 | `scripts/deploy.sh --rollback`(직전 버전). 서비스만 멈추려면 `sudo systemctl stop stocks` |
| 5 터널 | `sudo systemctl disable --now stocks-tunnel`, Cloudflare에서 공개 호스트 이름 삭제 |
| 7 가져오기 | 7단계의 '되돌리기'(DB 파일 삭제) |
| 9 키 전환 | 9단계의 '되돌리기' |
| 10 대시보드 정리 | `dashboard-cleanup.md`의 각 순서 |
