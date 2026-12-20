# Lichess PGN → Apache Parquet

`.pgn.zst` 파일을 스트리밍으로 압축 해제하고, 한 경기씩 파싱해 한 행으로 저장합니다. 전체 PGN을 디스크에 풀지 않습니다.

```sh
go run . lichess_db_standard_rated_2025-01.pgn.zst
go run . -o games.parquet -workers 8 -row-group-size 1024 lichess_db_standard_rated_2025-01.pgn.zst
```

옵션은 파일명 앞에 지정합니다. 기본 출력은 입력 파일과 같은 경로의 `.parquet`입니다. 기존 출력 파일이 있으면 실패하며 덮어쓰지 않습니다. 실패한 변환은 임시 파일을 삭제합니다. 출력은 Zstandard 압축을 사용합니다.

## 스키마

| 컬럼 | 형식 | 의미 |
|---|---|---|
| game_type | LIST<BOOLEAN> (길이 4) | Bullet, Blitz, Rapid, Classical 순서의 one-hot |
| white_elo | UINT32 | 백 레이팅 |
| black_elo | UINT32 | 흑 레이팅 |
| result | LIST<BOOLEAN> (길이 3) | 0-1, 1-0, 1/2-1/2 순서의 one-hot |
| ply_list | LIST<STRUCT> | 주 수순의 각 반수(ply) |
| movement | FIXED_LEN_BYTE_ARRAY(2) | 아래의 이동 인코딩 |
| time | nullable UINT32 | 해당 수 직후 `[%clk]` 잔여 시간(초) |

`movement`는 little-endian uint16입니다. 비트 0–5는 출발 칸, 6–11은 도착 칸, 12–14는 승격이며, 비트 15는 0입니다. 칸 번호는 a1=0, b1=1, …, h8=63입니다. 승격 코드는 없음=0, 나이트=1, 비숍=2, 룩=3, 퀸=4입니다. 캐슬링은 왕의 출발·도착 칸으로 표현합니다. 앙파상은 보드를 순서대로 재현하면 해석할 수 있습니다.

`time`은 수를 생각한 시간이 아니라 수를 둔 뒤 남은 시간입니다. 소수점 이하는 버리며, 시간 주석이 없으면 null, 실제 0초이면 0입니다.

Rated Bullet/Blitz/Rapid/Classical만 포함합니다(해당 종류의 tournament도 포함). 다른 종류, 미완료 결과, 레이팅 누락/`?`, 비표준 Variant, FEN 시작 경기는 제외하고 skipped로 집계합니다. 모든 행은 표준 초기 보드에서 시작합니다. PGN 파싱 오류, 잘못된 숫자/시간, 압축 손상은 변환을 중단합니다.

## 병렬 처리와 메모리 미리 읽기

압축 해제 → 제한된 메모리 버퍼 → 경기 분할 → 병렬 파싱 → 순서 복원 → 묶음 Parquet 저장 순서입니다. 압축 해제와 파싱·저장이 동시에 진행됩니다. 전체 파일을 먼저 압축 해제할 필요가 없습니다.

| 옵션 | 기본값 | 의미 |
|---|---|---|
| `-workers` | `runtime.GOMAXPROCS(0)` | 파싱 작업자 수 |
| `-prefetch-mib` | 1024 | 압축 해제된 PGN 미리 읽기 버퍼 상한(MiB). 0은 끄기 |
| `-queue-size` | `max(256, workers × 16)` | 경기 파싱 대기·결과 순서 복원을 위한 버퍼 크기 |
| `-batch-size` | 256 | Parquet에 한 번에 전달하는 경기 수 |
| `-row-group-size` | 1024 | Parquet 행 그룹의 경기 수 |
| `-decoder-workers` | 2 | Zstandard 디코더 동시성 |
| `-cpuprofile` | 사용 안 함 | 최초 30초 CPU 프로파일 파일 경로(기존 파일 덮어쓰기 금지) |

`-prefetch-mib 32768`은 압축 해제한 텍스트를 최대 32 GiB까지 메모리에 보관합니다. 4 MiB 청크를 필요할 때 할당하고 소비한 청크를 재사용합니다. 버퍼가 차면 압축 해제 작업이 기다립니다. 값은 4 MiB 단위로 내림되며, 0 또는 4 이상이어야 합니다. 입력이 작거나 소비가 빠르면 상한까지 메모리를 채우지 않습니다. 이 값은 전체 프로세스의 메모리 상한이 아닙니다. 파싱 중인 경기·결과·Parquet 행 그룹·디코더 메모리가 별도로 필요합니다.

경기 대기열과 처리 중인 결과는 최대 `queue-size + 2`개입니다(입력 스캐너와 현재 분할 중인 경기 별도). 단일 경기 텍스트 상한은 16 MiB입니다. Parquet 작성자는 한 개이며 출력 순서와 스키마는 기존과 동일합니다. 오류가 발생하면 새 작업 공급을 중단하고 작업자와 미리 읽기 작업을 정리합니다. 강제 종료나 SIGTERM 시 임시 파일이 남을 수 있으며, 중단 지점 재개는 지원하지 않습니다.

64코어/128스레드, 메모리 750 GiB 서버에서 시험할 설정:

```sh
nohup ./pgn-to-parquet-linux-amd64-prefetch \
  -workers 128 -prefetch-mib 32768 -queue-size 8192 \
  -batch-size 1024 -row-group-size 8192 \
  -o games-prefetch.parquet input.pgn.zst > convert-prefetch.log 2>&1 &
```

이미 실행 중인 이전 버전에는 적용되지 않습니다. 기존 작업의 진행분을 이어받을 수 없으므로 새 작업을 시작할 때 사용하세요. 프로파일이 필요하면 파일명 앞에 `-cpuprofile cpu.pprof`를 추가합니다. 프로파일은 30초 뒤 자동 저장되고 변환은 계속됩니다(그 전에 정상/오류 반환으로 끝나면 그때 저장). 분석 명령은 `go tool pprof -top cpu.pprof`입니다.

5초마다 표시하는 `prefetch-MiB`는 버퍼에 남은 압축 해제 텍스트 양입니다. 버퍼가 계속 차 있다면 압축 해제보다 후속 처리가 느린 것입니다. 비어 있다고 해서 반드시 디스크가 느린 것은 아니며 큐와 작업자 상태를 함께 봐야 합니다. `parser-busy`와 `writer-busy`는 해당 작업 안에서 경과한 시간 비율이며 OS CPU 사용률과 다릅니다. 완료된 작업을 기준으로 집계하므로 긴 작업은 구간별 수치가 치우칠 수 있습니다. `games/s`는 최근 구간 파싱 완료 속도이고, `written`은 작성자가 받은 행 수이며 최종 파일 공개 완료를 뜻하지 않습니다.

시작 로그의 `GOMAXPROCS`와 `NumCPU`도 확인하세요. 작업자 수를 늘려도 OS/컨테이너 CPU 제한을 해제하지는 않습니다. 메모리 미리 읽기는 입력 대기를 줄이지만 파싱·저장 병목 자체를 없애지는 않습니다. 실제 서버 성능은 해당 데이터로 측정해야 합니다.

```sh
go test ./...
go build -o pgn-to-parquet .
```
