# ser8 배포

**컨테이너로 옮긴 뒤(`container-cutover.md`)에는 stocks가 `apps` 계정의 rootless Podman 컨테이너(`deploy/podman/stocks.container`)로 돌고, 배포는 `deploy/podman/deploy.sh`로 한다. 2026-12-21부터는 공개 주소(터널)와 Google 로그인이 없고 tailnet 안에서만 열린다(`container-cutover.md` 'tailnet'). 아래의 터널·Google 로그인·401 확인은 그 전의 기록이다.** 옮기는 것은 `deploy/podman/cutover.sh` 한 번이다. 이 문서의 system 유닛 방식(`/home/stocks/stocks`, `scripts/deploy.sh`)은 옮기기 전과 되돌린 뒤에만 쓰고, 정리(`container-cutover.md` 끝)가 끝나면 없어진다.

stocks를 ser8에 설치하고 새 버전을 올리는 방법이다. 한 번만 하는 root 작업은 `deploy/install-ser8.sh` 하나에, 매번 하는 배포는 `scripts/deploy.sh`에, 대시보드에서 넘겨받는 전환은 `deploy/switch-over.sh`에 있다. 소유자가 처음 올릴 때의 전체 순서(Google, Cloudflare, 데이터 이전, 키 전환)는 `owner-checklist.md`다.

모양: 전용 OS 계정, 자체 환경 파일, systemd 유닛, 루프백 포트, Cloudflare 터널. 운영에서는 대시보드 터널에 `stocks.eno74.party` 경로를 더해 쓰고(2026-11-30), 전용 터널 유닛은 깔려 있지만 켜지 않았다(`owner-checklist.md` 5단계). 포트는 루프백의 `8092`다.

## 배치

```
/home/stocks/                     stocks 계정의 홈 (700)
  .ssh/authorized_keys            배포하는 계정의 공개 키 (install --ssh-key)
  stocks/                         (700) 유닛의 WorkingDirectory, 서비스에는 읽기 전용
    stocks-linux-amd64            서버 실행 파일 (ExecStart)
    stocks-linux-amd64.prev       직전 버전 (배포가 남긴다, 되돌리기용)
    web/dist/                     빌드한 화면 (STOCKS_WEB_DIR)
    web/dist.prev/                직전 화면
    server.env                    비밀값과 계정 (600, EnvironmentFile). 배포가 건드리지 않는다
    tunnel.env                    Cloudflare 터널 토큰 (600). 배포가 건드리지 않는다
    data/                         서비스가 쓸 수 있는 유일한 곳. 배포가 건드리지 않는다
      stocks.db                   STOCKS_DB
      backups/stocks-YYYYMMDD.db  일일 백업 최근 5개 (STOCKS_BACKUP_DIR)
/etc/systemd/system/stocks.service         서비스 (deploy/stocks.service)
/etc/systemd/system/stocks-tunnel.service  전용 터널 (deploy/stocks-tunnel.service). 선택이고 운영에서는 켜지 않았다
/etc/sudoers.d/stocks             stocks 계정이 `systemctl restart stocks`만 sudo로
```

비밀이 아닌 설정(`STOCKS_PUBLIC_URL=https://stocks.eno74.party`, `STOCKS_ADDR=127.0.0.1:8092`, DB·백업·화면 경로)은 유닛의 `Environment=`에 있다. `server.env`에는 비밀값과 계정만 둔다. 같은 이름이 `server.env`에 있으면 그쪽이 이기므로, 틀에는 그 이름들을 넣지 않았다.

## 설치 (root, 한 번)

```sh
cd <이 저장소>
bash deploy/install-ser8.sh --dry-run --ssh-key ~/.ssh/id_ed25519.pub   # 무엇을 할지 보기
sudo bash deploy/install-ser8.sh --ssh-key ~/.ssh/id_ed25519.pub
```

하는 일: `stocks` 계정과 그룹, 위 디렉터리와 권한, 배포 계정의 공개 키, 빈 `server.env`·`tunnel.env`(없을 때만, 600), 두 유닛 설치와 `stocks` enable(시작은 하지 않음, 첫 배포 전에는 실행 파일이 없다), sudoers 한 줄(`visudo -c`로 검사한 뒤 설치). 여러 번 돌려도 같은 결과이고, 이미 있는 `server.env`·`tunnel.env`는 읽지도 고치지도 않는다(소유자·권한만 맞춘다). 유닛 파일을 고친 뒤 다시 돌리면 새 유닛이 설치된다(적용은 다음 `systemctl restart stocks`).

`--undo`는 두 유닛과 sudoers 파일을 지운다. 계정, 홈, DB, 환경 파일은 남긴다.

유닛의 제한: 메모리 `MemoryHigh=1536M`·`MemoryMax=2G`·`MemorySwapMax=512M`, 작업 수 `TasksMax=128`, `CPUWeight=50`(같은 기계의 다른 서비스보다 뒤). 다른 홈 디렉터리는 보이지 않고 자기 디렉터리는 읽기 전용, `data/`만 쓴다. 사설·CGNAT 대역으로 나가는 패킷은 커널이 막는다(같은 기계와 내부망의 다른 서비스에 닿을 수 없다). 서버는 순수 Go(cgo 없음)이고 자식 프로세스를 띄우지 않는다. 이 유닛은 ser8에서 띄워 본 적이 없다(`systemd-analyze verify`만 통과). 뜨지 않으면 `journalctl -u stocks -n 50`을 보고 격리 옵션을 아래에서부터 하나씩 빼 가며 원인을 찾는다.

## 요약 토큰 (`STOCKS_SUMMARY_TOKEN`)

대시보드 서버가 `GET /api/summary`(`design.md` 7절)를 부를 때 쓰는 값이다. `server.env`에 없거나 32자 미만이면 그 경로는 503으로 꺼져 있고, 그 밖의 기능은 그대로다. 대시보드 쪽 이름은 `DASHBOARD_STOCKS_SUMMARY_TOKEN`이다. `deploy/switch-over.sh`가 없으면 만들어 양쪽에 넣는다(아래 '키 전환'). 손으로 넣거나 바꿀 때:

```sh
openssl rand -base64 48                        # 64자 한 줄. 화면의 값을 복사한다
sudoedit /home/stocks/stocks/server.env        # STOCKS_SUMMARY_TOKEN=<붙여넣기>  (따옴표·공백 없이)
sudo systemctl restart stocks
```

같은 값을 대시보드 `server.env`의 `DASHBOARD_STOCKS_SUMMARY_TOKEN`에도 넣고 대시보드를 다시 시작한다. 값은 두 환경 파일에만 둔다: 저장소·채팅·스크린샷에 남기지 않는다. 바꿀 때는 새 값을 양쪽에 넣고 둘 다 다시 시작한다(그 사이 요약 카드는 "가져오지 못함"). 끄려면 줄의 값을 지우고 다시 시작한다. 서버 로그에는 변수 이름만 나온다(`STOCKS_SUMMARY_TOKEN is empty or shorter than 32 characters: GET /api/summary is off`).

## 배포 (배포 계정, 매번)

```sh
scripts/deploy.sh                # 검증 → 빌드 → 올리기 → 교체 → 재시작 → 상태 확인, 실패하면 이전 버전으로
scripts/deploy.sh --skip-checks  # 검증 없이 (방금 검증을 따로 돌렸을 때)
scripts/deploy.sh --rollback     # 직전 배포 이전 버전으로
```

기본으로 `stocks@localhost`에 ssh로 들어간다(ser8에서 돌릴 때). 다른 기계에서는 `STOCKS_DEPLOY_HOST=stocks@ser8`. 경로·주소는 `STOCKS_DEPLOY_DIR`, `STOCKS_DEPLOY_ADDR`로 바꾼다.

1. `npm --prefix web ci`, 그리고 검증 전부(`features.md` '검증'과 같음: gofmt, vet 두 번, `go test` 두 번, 웹 compile·test·lint, 고지 파일 `--check`). 빌드와 테스트는 `guard`가 있으면 그 안에서 돈다(ser8은 다른 운영 서비스와 같이 쓰는 기계다). `go test`는 `scripts/go-test.sh`로 돌아 시험의 임시 폴더가 `/dev/shm`에 있고(없으면 `/tmp`), 통과하든 실패하든 끊기든 지워진다.
2. `npm --prefix web run build`, `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath ./cmd/server`. **`-tags dev` 없이.** 실행 파일에 dev 전용 표식(CI와 같은 목록)이 있으면 올리지 않고 멈춘다.
3. `stocks-linux-amd64.new`, `web/dist.new`로 올린다(실패해도 돌고 있는 버전은 그대로).
4. ser8에서 `scripts/deploy-remote.sh swap`: 지금 버전을 `.prev`로 남기고 새 것으로 바꾼 뒤 `sudo -n systemctl restart stocks`.
5. 상태 확인: 20초 안에 유닛이 `active`이고 `http://127.0.0.1:8092/api/auth/me`가 401(세션 없이 서버가 직접 답함)이며, 3초 뒤에도 `active`인지.
6. 실패하면 `.prev`를 제자리로 돌리고(실패한 것은 `.failed`로 남김) 다시 시작해 같은 확인을 한다. 스크립트는 실패로 끝난다.

자동투자가 실주문 모드(`STOCKS_TRADING_MODE=live`)로 도는 동안에는 장 중에 배포하지 않는다(국내 09:00~15:30과 애프터마켓 20:00까지, 미국 정규장): 재시작하는 동안 미체결 주문은 토스에 그대로 서 있고, 서버는 다시 뜬 뒤 대사를 통과해야 움직인다(`trading.md` 8절 '재시작 때 복구'). 배포는 환경 파일을 바꾸지 않으므로 모드를 바꾸지 않는다. 페이퍼 모드는 이 제한이 없다.

`server.env`, `tunnel.env`, `data/`는 읽지도 옮기지도 않는다. 첫 배포는 되돌아갈 이전 버전이 없다. 그때 실패하면 대개 `server.env`의 Google 값이 비어 있는 것이다(배포 빌드는 Google 클라이언트 없이는 시작하지 않는다).

## 배포 뒤 확인

- `systemctl is-active stocks`, `journalctl -u stocks -n 30`. 키·이메일·토큰·상위 응답 본문이 나오지 않아야 한다.
- `curl -s -o /dev/null -w '%{http_code}\n' https://stocks.eno74.party/api/stocks/watchlist` → `401`.
- `curl -s -o /dev/null -w '%{http_code}\n' https://stocks.eno74.party/api/summary` → 요약 토큰을 넣었으면 `401`, 아직이면 `503`(꺼짐). `200`이나 `404`면 잘못된 것이다. 토큰까지 확인하려면(값이 화면·명령 기록·프로세스 목록에 남지 않는다):
  ```sh
  sudo sed -n 's/^STOCKS_SUMMARY_TOKEN=/Authorization: Bearer /p' /home/stocks/stocks/server.env \
    | curl -s -o /dev/null -w '%{http_code}\n' -H @- http://127.0.0.1:8092/api/summary     # 200
  ```
- `curl -sI https://stocks.eno74.party/ | grep -iE 'content-security-policy|strict-transport-security'` → 두 줄.
- 브라우저로 `https://stocks.eno74.party` 로그인.

## 데이터 가져오기

대시보드 백업에서 주식 자료를 옮기는 하위 명령이다. 절차는 `migration-plan.md` 2절과 `owner-checklist.md` 7단계. ser8에서는 `sudo bash deploy/import-from-dashboard.sh`가 백업 고르기, 가져오기, 검증, 설치, 실패 시 되돌리기를 한 번에 한다(아래 '손으로 가져오기'와 같은 순서와 검사).

```
stocks-linux-amd64 import -from <대시보드 백업 파일> -db <stocks.db> -accounts <이메일,이메일,...>
```

- 원본은 읽기 전용·immutable로 연다(SQLite가 옆에 아무 파일도 만들지 않는다). 옆에 `-wal` 파일이 있으면 운영 중인 DB로 보고 멈춘다. 주식 표(`migration-plan.md` 2.1)와 고른 계정의 `users` 행 밖은 읽지 않는다.
- `-accounts`의 계정은 `users.id`·`google_sub`를 그대로 가져온다. 계정별 표는 그 계정들의 행만, 시장 자료는 전부. 이 서비스에 로그인하는 계정은 소유자 하나이므로 넘기는 것도 소유자 주소 하나다.
- 다시 돌려도 된다: 기본 키로 합친다(원본 값이 이기고, 대상에만 있는 행은 남는다). 고른 계정의 관심 종목은 원본 것으로 바뀐다. 대상의 같은 `id`가 다른 Google 계정이면 아무것도 쓰지 않고 멈춘다.
- 한 트랜잭션이다. 원본에서 고른 행이 대상에 하나라도 그대로 없으면, 또는 외래 키 검사에 걸리면 되돌리고 멈춘다.
- 원본에 표나 열이 없으면 표·열 이름을 대며 멈춘다. 다만 다시 받으면 되는 캐시(`stock_event_fetches`, `stock_disclosure_fetches`, `market_series`)는 건너뛰고 그 표 줄에 `skipped (not in source)`를 적는다(옛 백업, `migration-plan.md` 2.1).
- 출력: 계정 수와 `users.id`, 표별 원본 행 수·대상 행 수·늘어난 수·최신 날짜, `integrity_check`. 이메일은 출력하지 않는다.

### 스크립트 (`deploy/import-from-dashboard.sh`)

- root로만 돈다(`--dry-run`도. 대시보드 백업은 root만 읽는다). `--dry-run`은 고른 백업과 할 일을 출력하고 아무것도 하지 않는다. `--from <파일>`로 백업을 직접 고른다.
- 계정은 `server.env`의 `STOCKS_OWNER_EMAIL` 한 줄만 읽는다(같은 이름이 여러 번이면 마지막 줄, systemd와 같다). 대시보드의 다른 계정은 가져오지 않는다. 주소는 출력하지 않는다. 주소는 `import`의 `-accounts` 인자로 넘어가므로 실행되는 몇 초 동안 프로세스 목록에 보인다(손으로 할 때와 같다).
- 매번 백업에서 새 DB를 만든다(합치지 않는다). 그래서 출력의 `source`와 `target`이 표마다 같아야 하고, 다시 돌려도 결과는 그 백업 하나로 정해진다. 바꿔 놓기 전의 DB는 `data/stocks-before-import-YYYYMMDD-HHMMSS.db`로 남기고 지우지 않는다.
- 바꿔 놓은 뒤 30초 안에 `http://127.0.0.1:8092/api/stocks/watchlist`가 401로 답하지 않거나 서비스가 내려가면, 남겨 둔 DB를 제자리에 되돌리고 다시 시작한다. 중간에 끊겨도(Ctrl-C) 같다.
- 테스트(`cmd/server/import_script_test.go`)는 `IMPORT_*` 환경변수로 경로·`systemctl`·주소를 임시 디렉터리의 가짜로 바꿔 root 없이 돌린다.

### 손으로 가져오기

스크립트가 하는 일을 손으로 하는 순서다. 스크립트를 쓸 수 없을 때(다른 기계, 스크립트가 모르는 배치) 쓴다:

```sh
sudo ls /home/dashboard/*/backups/                        # 가장 최근 dashboard-YYYYMMDD.db 를 고른다
sudo install -d -m 700 /root/stocks-import
sudo cp /home/dashboard/<대시보드 디렉터리>/backups/dashboard-YYYYMMDD.db /root/stocks-import/
sudo /home/stocks/stocks/stocks-linux-amd64 import \
     -from /root/stocks-import/dashboard-YYYYMMDD.db \
     -db /root/stocks-import/stocks.db \
     -accounts '<소유자 이메일>'
```

- `accounts: 1 (user ids …)`. 소유자 계정이 대시보드에 없으면 "account 1 of -accounts is not in the source"로 멈추고 아무것도 쓰지 않는다.
- 표마다 `source`와 `target`이 같다(`skipped (…)`인 캐시 표는 빼고). 마지막 두 줄이 `foreign_key_check: no rows`, `integrity_check: ok`.

같은 계산을 양쪽에서 돌려 비교한다. 일봉만으로 정해지는 계산이라 글자 하나까지 같아야 한다:

```sh
cd /root/stocks-import
sudo /home/stocks/stocks/stocks-linux-amd64 backtest -db dashboard-YYYYMMDD.db -market KR -json | sudo tee a.json >/dev/null
sudo /home/stocks/stocks/stocks-linux-amd64 backtest -db stocks.db -market KR -json | sudo tee b.json >/dev/null
sudo cmp a.json b.json && echo same       # US도 같은 방법
```

맞으면 새 DB를 서비스 자리에 놓는다:

```sh
sudo systemctl stop stocks
sudo mv /home/stocks/stocks/data/stocks.db /home/stocks/stocks/data/stocks-before-import-YYYYMMDD.db   # 있으면
sudo install -o stocks -g stocks -m 600 /root/stocks-import/stocks.db /home/stocks/stocks/data/stocks.db
sudo rm -f /home/stocks/stocks/data/stocks.db-wal /home/stocks/stocks/data/stocks.db-shm
sudo systemctl start stocks
sudo rm -rf /root/stocks-import        # 사본 삭제. 대시보드의 원본 백업과 운영 DB는 그대로
```

## 키 전환 (`deploy/switch-over.sh`)

대시보드의 주식을 끄고 stocks가 넘겨받는 전환이다(`owner-checklist.md` 9단계, 순서의 이유는 `migration-plan.md` 3절).

```sh
sudo bash deploy/switch-over.sh --dry-run    # 지금 상태와 계획을 출력하고 아무것도 바꾸지 않는다
sudo bash deploy/switch-over.sh              # 전환
sudo bash deploy/switch-over.sh --rollback   # 대시보드로 되돌리기
```

옵션: `--force`(정규장 중에도 진행), `--no-import`(stocks DB를 그대로 두고 4를 건너뜀), `--dashboard-env <파일>`(systemd가 대시보드 환경 파일을 알려 주지 않을 때).

- root로만 돈다(`--dry-run`도. 두 `server.env`는 각 계정만 읽는다). 대시보드의 환경 파일 위치는 `systemctl show -p EnvironmentFiles dashboard`로 얻는다(대시보드 디렉터리 이름을 이 저장소에 적지 않는다).
- 값을 출력하지 않는다: 키는 이름만, 토큰은 길이만. 환경 파일의 값은 bash 안에서만 다루고 다른 명령의 인자로 넘기지 않는다(토큰은 `curl -H @-`의 표준 입력으로). stocks 로그는 그대로 보여 주지 않고 센 것만 말한다(토스·한투가 켜졌는지, 실패한 호출 수와 HTTP 상태, 숫자뿐인 `candles`·`grades` 줄).
- 환경 파일을 고칠 때: 그 실행에서 처음 고치기 전에 같은 디렉터리에 `server.env.before-switch-<날짜-시각>`(600, 같은 소유자)로 사본을 두고, 같은 디렉터리의 임시 파일에 쓴 뒤 소유자·권한을 맞춰 `mv`로 바꾼다. 주석과 다른 줄은 그대로다. `STOCKS_SUMMARY_TOKEN`·`DASHBOARD_STOCKS_SUMMARY_TOKEN`·`DASHBOARD_STOCKS_URL`은 그 이름의 마지막 줄을 그 자리에서 채우고(없으면 끝에 더함), 제공자 키는 stocks `server.env` 끝의 구역에 넣는다:
  ```
  # >>> deploy/switch-over.sh: provider keys copied from the dashboard's server.env.
  …
  TOSS_CLIENT_ID=…
  # <<< deploy/switch-over.sh
  ```
  systemd는 같은 이름의 마지막 줄을 쓰므로 위쪽의 빈 줄을 이긴다. 값은 대시보드 파일에 적힌 그대로(따옴표 포함) 옮긴다. `--rollback`은 이 구역만 지운다(손으로 넣은 키는 건드리지 않고, 남아 있으면 경고한다).
- 대시보드가 주식을 껐는지는 로그인 없이 `https://dash.eno74.party/api/stocks/watchlist`로 본다: 대시보드가 주식을 맡고 있으면 401(세션 없음), 스위치가 켜지면 그 라우트가 없어 404. 대시보드는 루프백에서 듣지 않으므로 공개 주소로 묻는다(다른 주소로 물으려면 `SWITCH_DASHBOARD_URL`).
- 최신 자료(4): 대시보드는 시작할 때와 그 뒤 24시간마다 `backups/dashboard-YYYYMMDD.db`를 만들고 **그 날짜의 파일이 있으면 건너뛴다**(대시보드 `cmd/server/backup.go`). 그래서 전환하는 날 이미 백업이 있으면 3의 재시작으로는 새 백업이 생기지 않는다. 스크립트는 재시작 직전에 오늘 백업을 같은 디렉터리의 `dashboard-YYYYMMDD.db.before-switch-<시각>`으로 옮겨(대시보드의 5개 보관 규칙이 세지 않는 이름) 대시보드가 스위치가 켜진 채 시작하면서 새 백업을 만들게 하고, 재시작보다 새것인 백업이 나타나기를 기다려(기본 300초) `import-from-dashboard.sh --from <그 백업>`으로 가져온다. 운영 중인 `dashboard.db`는 대시보드 말고는 아무도 열지 않는다. 새 백업이 나타나지 않으면 옮겨 둔 것을 제자리에 돌려놓고 되돌린다. 옮겨 둔 파일은 지우지 않는다(끝에 경로를 출력한다).
- 가져오기를 하지 않는 경우: stocks `server.env`에 스크립트의 구역이 이미 있으면(앞선 실행이 키를 옮겼으면) stocks가 모으고 있으므로 가져오지 않는다. 구역은 없는데 stocks에 증권사 키(`TOSS_*`, `KIS_*`)가 손으로 들어 있으면 어느 쪽 자료가 맞는지 스크립트가 정하지 않고 멈춘다(`--no-import`로 stocks DB를 지키거나, 그 키를 비우고 다시 돌린다).
- 6의 확인 가운데 stocks가 응답하지 않거나 토큰으로 `GET /api/summary`가 200이 아니면 실패다. 토스·한투의 호출 실패(401·403)와 대시보드 토큰으로 공개 주소를 부른 결과는 경고로만 알린다. 대시보드의 요약 카드 자체(`/api/stocks-summary`)는 소유자 세션이 있어야 해서 스크립트가 부르지 못한다. 브라우저에서 본다.
- 실패하면(3에서 스위치를 넣은 뒤) `--rollback`과 같은 일을 한다: stocks의 구역 삭제 → stocks 재시작 → 대시보드 `DASHBOARD_STOCKS_URL` 비움 → 대시보드 재시작(401로 돌아오는지 확인). 이 실행이 스위치도 키도 바꾸지 않았으면(다시 돌린 것이면) 되돌리지 않고 실패만 알린다.
- 다시 돌리면 이미 된 것은 건너뛴다: 토큰이 양쪽에 같으면 그대로, 스위치가 켜져 있고 404면 대시보드를 재시작하지 않고, 옮길 키가 없으면 stocks도 재시작하지 않는다.
- 테스트(`cmd/server/switch_script_test.go`)는 `SWITCH_*` 환경변수로 경로·`systemctl`·`journalctl`·주소·시각을 임시 디렉터리의 가짜로 바꿔 root 없이 돌린다: 전환과 다시 돌리기, stocks에 이미 있는 키, 대시보드 재시작 실패와 stocks 재시작 실패 뒤의 되돌리기, `--rollback`과 다시 전환, `--dry-run`, 장중 멈춤과 `--force`. 모든 실행에서 두 환경 파일의 값이 출력에 없는지 본다.

### 어느 키를 누가 쓰나

두 서버의 `server.env`에서 이름이 같다(대시보드 `.env.example`과 이 저장소 `deploy/server.env.example`). 스위치(`DASHBOARD_STOCKS_URL`)가 켜진 대시보드는 `internal/stocks`를 만들지 않으므로 그 패키지만 읽던 키는 쓰지 않는다(대시보드 `main`의 `os.Getenv` 호출로 확인, dashboard #107 기준).

| 키 | stocks에서 | 스위치를 켠 대시보드에서 | 대시보드 파일에서 지워도 되나 |
|---|---|---|---|
| `TOSS_CLIENT_ID`, `TOSS_CLIENT_SECRET` | 시세·차트·실시간 | 안 씀 | 정리 때(`dashboard-cleanup.md`). 그 전에는 되돌리기용으로 둔다 |
| `KIS_APP_KEY`, `KIS_APP_SECRET` | 미국 지수·컨센서스·재무·수급·뉴스 | 안 씀 | 위와 같음 |
| `DART_API_KEY` | 공시·종목 일정·재무 | 안 씀 | 위와 같음 |
| `DATA_GO_KR_API_KEY` | 배당·옵션·VKOSPI | 안 씀 | 위와 같음 |
| `ALPHAVANTAGE_API_KEY` | 미국 실적일·EPS 추정치·실적 서프라이즈 예상치 | 안 씀 | 위와 같음 |
| `FRED_API_KEY` | 시장 날씨·변동성 지수 | 안 씀(시장 날씨·심리 지표가 `internal/stocks`에 있다) | 위와 같음 |
| `ECOS_API_KEY` | 경제 지표·원/달러·반도체 물가 | **씀**: `internal/economy`의 `/api/economy/usdkrw`(시장 날씨의 원/달러 선), `/api/economy/indicators`(화면은 쓰지 않음) | 안 된다. 양쪽에 둔다 |

토큰을 폐기하는 것은 토스뿐이다(새 토큰이 앞의 것을 무효로 만든다). 한투는 키당 호출 한도를 나눠 쓰고, 나머지는 같은 키를 두 서버가 써도 한도만 같이 쓴다.

### 손으로 전환하기

스크립트를 쓸 수 없을 때의 같은 순서다. `<대시보드 server.env>`는 `systemctl show -p EnvironmentFiles --value dashboard`가 알려 준다.

```sh
# 0. 요약 토큰이 없으면 ('요약 토큰' 절)
# 1. 대시보드 주식 끄기. 오늘 백업이 이미 있으면 먼저 옆으로 옮긴다(재시작 때 새로 만들게)
sudo ls <대시보드 디렉터리>/backups/
sudo mv <대시보드 디렉터리>/backups/dashboard-<오늘>.db <대시보드 디렉터리>/backups/dashboard-<오늘>.db.before-switch
sudoedit <대시보드 server.env>      # DASHBOARD_STOCKS_URL=https://stocks.eno74.party
                                    # DASHBOARD_STOCKS_SUMMARY_TOKEN=<stocks의 STOCKS_SUMMARY_TOKEN과 같은 값>
                                    # DASHBOARD_STOCKS_EMAIL 은 그대로 둔다
sudo systemctl restart dashboard
curl -s -o /dev/null -w '%{http_code}\n' https://dash.eno74.party/api/stocks/watchlist    # 404 (401이면 아직 대시보드가 맡고 있다)
# 2. 재시작 때 생긴 백업 가져오기
sudo bash deploy/import-from-dashboard.sh --dry-run     # backup: 이 오늘 날짜인지 본다
sudo bash deploy/import-from-dashboard.sh
# 3. 키 옮기기: 대시보드 server.env의 위 표의 값을 같은 이름으로. 대시보드 쪽은 지우지 않는다
sudoedit /home/stocks/stocks/server.env
# 4.
sudo systemctl restart stocks
sudo journalctl -u stocks --since '-10 min'             # candles KR: N series, … 0 failed / grades: N accounts, …
```

되돌리기: `sudoedit /home/stocks/stocks/server.env`에서 키 값을 지우고 `sudo systemctl restart stocks`, **그다음** 대시보드 `server.env`에서 `DASHBOARD_STOCKS_URL`의 값을 지우고 `sudo systemctl restart dashboard`. `DASHBOARD_STOCKS_EMAIL`과 요약 토큰은 그대로 둔다.
