# 월별 기보로 학습하기

이 문서의 명령은 저장소 루트에서 실행한다. 실제 데이터가 필요 없는 경우 [CPU 예제](../README.md)부터 실행한다.

## 1. 데이터 준비

[Lichess 공개 데이터베이스](https://database.lichess.org/)의 Standard rated games에서 월별 용량을 확인한다. 수십 GB의 압축 원본과 변환 파일을 함께 보관할 공간이 필요하다.

```bash
./download/month.sh 2025-01
./scripts/encode.sh data/raw/lichess_db_standard_rated_2025-01.pgn.zst data/parquet/2025-01.parquet
```

다운로드 중단 시 같은 명령을 실행하면 .part 파일부터 이어 받는다. zstd 무결성 검사를 통과한 파일만 최종 이름으로 옮긴다. 이미 압축 원본이 있으면 두 번째 명령에 해당 경로를 넘긴다. 변환기는 기존 Parquet을 덮어쓰지 않는다. 변환 병렬도와 읽기 버퍼는 명령 앞에 `WORKERS=8 PREFETCH_MIB=256`처럼 지정한다.

## 2. 변환 확인

```bash
(cd train && uv sync --locked)
train/.venv/bin/python analysis/summary.py data/parquet/*.parquet --limit 10000
```

파일별 전체 행 수와 앞부분 표본의 경기 유형별 건수, 양쪽 레이팅 평균을 출력한다. 첫 10,000건은 무작위 표본이 아니다. 전체를 집계하려면 `--limit 0`을 사용한다.

## 3. 학습

```bash
# 우선 첫 1,000게임만 사용한다.
./scripts/train.sh --device cpu --epochs 1 --batch-size 8 --max-games 1000

# 충분한 자원이 있는 CUDA 장비에서 전체 파일을 학습한다.
./scripts/train.sh --device cuda --epochs 3 --batch-size 128 --precision float32
```

스크립트는 data/parquet 바로 아래의 파일을 이름순으로 연결한다. 전체에서 앞 95%를 학습에, 뒤 5%를 검증에 쓴다. 월별 파일을 늘리면 검증 대상도 달라진다. 플레이어별 분리나 독립 테스트 분할은 수행하지 않는다. 로더는 현재 파일과 다음 파일의 선택 구간을 메모리에 올릴 수 있으므로 전체 실행 전 RAM을 확인한다.

실행 시 표시되는 `outputs/train.*` 안에 checkpoints와 run이 생긴다. 체크포인트는 에포크 단위로 저장한다. 여러 GPU나 재개 옵션은 [학습 안내](../train/README.md)를 따른다. 해당 문서의 명령은 train 폴더 기준이다.

## 4. 같은 검증 구간 재평가

```bash
# 실제 출력된 폴더 이름으로 바꾼다.
train/.venv/bin/python evaluation/evaluate.py outputs/train.XXXXXXXX/run
```

run/model.pt와 run/run.json을 함께 사용한다. 저장된 파일 순서, 게임 수 제한, 검증 비율을 불러오며 원본 경로, 크기, 수정 시각 및 전처리 코드가 달라지면 중단한다. CPU float32로 실행하므로 GPU 혼합 정밀도와 미세한 차이가 생길 수 있다. 대규모 검증은 오래 걸린다. 다른 시스템에서 생성한 가중치는 출처를 확인한 후 사용한다.
