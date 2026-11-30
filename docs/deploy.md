# ser8 배포

stocks를 ser8에 설치하고 새 버전을 올리는 방법이다. 한 번만 하는 root 작업은 `deploy/install-ser8.sh` 하나에, 매번 하는 배포는 `scripts/deploy.sh`에 있다. 소유자가 처음 올릴 때의 전체 순서(Google, Cloudflare, 데이터 이전, 키 전환)는 `owner-checklist.md`다.

모양은 harness study와 같다: 전용 OS 계정, 자체 환경 파일, systemd 유닛, 루프백 포트, 별도 터널. 포트 `8092`(대시보드 `8090`, study `8091`, vaultwarden `8222`와 겹치지 않음).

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
/etc/systemd/system/stocks-tunnel.service  터널 (deploy/stocks-tunnel.service)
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

유닛의 제한: 메모리 `MemoryHigh=1536M`·`MemoryMax=2G`·`MemorySwapMax=512M`, 작업 수 `TasksMax=128`, `CPUWeight=50`(대시보드·vaultwarden보다 뒤). 다른 홈 디렉터리는 보이지 않고 자기 디렉터리는 읽기 전용, `data/`만 쓴다. 사설·tailnet 대역으로 나가는 패킷은 커널이 막는다(tailnet 주소에서 듣는 대시보드에 닿을 수 없다). 서버는 순수 Go(cgo 없음)이고 자식 프로세스를 띄우지 않는다. 이 유닛은 ser8에서 띄워 본 적이 없다(`systemd-analyze verify`만 통과). 뜨지 않으면 `journalctl -u stocks -n 50`을 보고 격리 옵션을 아래에서부터 하나씩 빼 가며 원인을 찾는다.

## 요약 토큰 (`STOCKS_SUMMARY_TOKEN`)

대시보드 서버가 `GET /api/summary`(`design.md` 7절)를 부를 때 쓰는 값이다. `server.env`에 없거나 32자 미만이면 그 경로는 503으로 꺼져 있고, 그 밖의 기능은 그대로다.

```sh
openssl rand -base64 48                        # 64자 한 줄. 화면의 값을 복사한다
sudoedit /home/stocks/stocks/server.env        # STOCKS_SUMMARY_TOKEN=<붙여넣기>  (따옴표·공백 없이)
sudo systemctl restart stocks
```

같은 값을 대시보드 서버의 환경 파일에도 넣고 대시보드를 다시 시작한다(변수 이름과 방법은 대시보드 문서). 값은 두 환경 파일에만 둔다: 저장소·채팅·스크린샷에 남기지 않는다. 바꿀 때는 새 값을 양쪽에 넣고 둘 다 다시 시작한다(그 사이 요약 카드는 "가져오지 못함"). 끄려면 줄의 값을 지우고 다시 시작한다. 서버 로그에는 변수 이름만 나온다(`STOCKS_SUMMARY_TOKEN is empty or shorter than 32 characters: GET /api/summary is off`).

## 배포 (배포 계정, 매번)

```sh
scripts/deploy.sh                # 검증 → 빌드 → 올리기 → 교체 → 재시작 → 상태 확인, 실패하면 이전 버전으로
scripts/deploy.sh --skip-checks  # 검증 없이 (방금 검증을 따로 돌렸을 때)
scripts/deploy.sh --rollback     # 직전 배포 이전 버전으로
```

기본으로 `stocks@localhost`에 ssh로 들어간다(ser8에서 돌릴 때). 다른 기계에서는 `STOCKS_DEPLOY_HOST=stocks@ser8`. 경로·주소는 `STOCKS_DEPLOY_DIR`, `STOCKS_DEPLOY_ADDR`로 바꾼다.

1. `npm --prefix web ci`, 그리고 검증 전부(README '검증'과 같음: gofmt, vet 두 번, `go test` 두 번, 웹 compile·test·lint, 고지 파일 `--check`). 빌드와 테스트는 `guard`가 있으면 그 안에서 돈다(ser8은 대시보드·vaultwarden과 같은 기계다).
2. `npm --prefix web run build`, `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath ./cmd/server`. **`-tags dev` 없이.** 실행 파일에 dev 전용 표식(CI와 같은 목록)이 있으면 올리지 않고 멈춘다.
3. `stocks-linux-amd64.new`, `web/dist.new`로 올린다(실패해도 돌고 있는 버전은 그대로).
4. ser8에서 `scripts/deploy-remote.sh swap`: 지금 버전을 `.prev`로 남기고 새 것으로 바꾼 뒤 `sudo -n systemctl restart stocks`.
5. 상태 확인: 20초 안에 유닛이 `active`이고 `http://127.0.0.1:8092/api/auth/me`가 401(세션 없이 서버가 직접 답함)이며, 3초 뒤에도 `active`인지.
6. 실패하면 `.prev`를 제자리로 돌리고(실패한 것은 `.failed`로 남김) 다시 시작해 같은 확인을 한다. 스크립트는 실패로 끝난다.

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
- `-accounts`의 계정(소유자와 구성원)은 `users.id`·`google_sub`를 그대로 가져온다. 계정별 표는 그 계정들의 행만, 시장 자료는 전부.
- 다시 돌려도 된다: 기본 키로 합친다(원본 값이 이기고, 대상에만 있는 행은 남는다). 고른 계정의 관심 종목은 원본 것으로 바뀐다. 대상의 같은 `id`가 다른 Google 계정이면 아무것도 쓰지 않고 멈춘다.
- 한 트랜잭션이다. 원본에서 고른 행이 대상에 하나라도 그대로 없으면, 또는 외래 키 검사에 걸리면 되돌리고 멈춘다.
- 원본에 표나 열이 없으면 표·열 이름을 대며 멈춘다. 다만 다시 받으면 되는 캐시(`stock_event_fetches`, `stock_disclosure_fetches`, `market_series`)는 건너뛰고 그 표 줄에 `skipped (not in source)`를 적는다(옛 백업, `migration-plan.md` 2.1).
- 출력: 계정 수와 `users.id`, 표별 원본 행 수·대상 행 수·늘어난 수·최신 날짜, `integrity_check`. 이메일은 출력하지 않는다.

### 스크립트 (`deploy/import-from-dashboard.sh`)

- root로만 돈다(`--dry-run`도. 대시보드 백업은 root만 읽는다). `--dry-run`은 고른 백업, 계정 수, 할 일을 출력하고 아무것도 하지 않는다. `--from <파일>`로 백업을 직접 고른다.
- 계정은 `server.env`의 `STOCKS_OWNER_EMAIL`·`STOCKS_MEMBER_EMAILS` 두 줄만 읽는다(같은 이름이 여러 번이면 마지막 줄, systemd와 같다). 주소는 출력하지 않는다. 주소는 `import`의 `-accounts` 인자로 넘어가므로 실행되는 몇 초 동안 프로세스 목록에 보인다(손으로 할 때와 같다).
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
     -accounts '<소유자 이메일>,<구성원 이메일>,<구성원 이메일>'
```

- `accounts: 3 (user ids …)`가 넘긴 계정 수와 같다. 계정이 대시보드에 없으면 "account N of -accounts is not in the source"로 멈추고 아무것도 쓰지 않는다(그 구성원을 빼고 다시 돌린다. 처음 로그인할 때 새로 생긴다).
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
