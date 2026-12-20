# 보고서 표 8 재현 방법

같은 1에포크 모델에서 다음 에포크의 학습률을 바꾸면 검증 MAE가 어떻게 달라지는지 비교한다. [재현 스크립트](../scripts/reproduce.sh)는 두 번째 실행에서 첫 번째 실행의 1에포크 체크포인트를 읽는다. 두 경로는 가중치와 Adam 상태를 공유한다.

## 1. CPU에서 실행 절차 확인

macOS 또는 Linux에 Git, Bash, tar, Python 3, [uv](https://docs.astral.sh/uv/), Go 1.25.1 이상, zstd를 설치한다. 첫 실행에는 인터넷 연결이 필요하다. uv가 Python 3.12.12와 잠금 파일에 지정된 패키지를 준비한다. Linux에서는 CPU로 실행해도 CUDA 관련 의존성이 설치된다.

```bash
git clone https://github.com/seonwoo0808/chess-rating-prediction.git
cd chess-rating-prediction
./scripts/reproduce.sh sample
```

1. [합성 대국 6건](../examples/sample.pgn)을 압축한 뒤 Go로 Parquet으로 변환한다. 월별 원본은 받지 않는다.
2. 학습 전용 저장소를 새 실행 폴더에 내려받고 두 커밋의 소스를 분리한다. 작업 중인 브랜치는 변경하지 않는다.
3. 앞 4건으로 학습하고 뒤 2건으로 검증한다. CPU, float32, 배치 2, Python 복원기를 사용한다.
4. 학습률을 유지해 2에포크까지 학습한다. 이어 1에포크 상태에서 다시 시작해 학습률을 에포크마다 0.3배로 줄이며 총 3에포크까지 학습한다.

| 실험 | 학습 코드 | 에포크별 학습률 |
|---|---|---|
| 학습률 유지 | [0164f90](https://github.com/seonwoo0808/chess-rating-prediction-train/tree/0164f90e5b759de0fcce4e47347c5fead9829be7) | 0.0001 → 0.0001 |
| StepLR | [acca61e](https://github.com/seonwoo0808/chess-rating-prediction-train/tree/acca61edb6ed44fe28a8065464e74d5e2d4713d7) | 0.0001 공유 → 0.00003 → 0.000009 |

두 버전은 수 직후의 보드, 잔여 시간, 기록 유무와 학습형 절대 위치 임베딩을 사용한다. 현재 [train](../train)과 `./scripts/run_example.sh`는 후속 RoPE 모델이므로 위 체크포인트와 호환되지 않는다.

## 2. 출력 확인

터미널 첫 줄의 `Run directory` 아래에 다음 파일이 생긴다.

| 경로 | 용도 |
|---|---|
| `baseline/checkpoints/epoch-000001.pt` | 두 학습 경로의 공통 출발점 |
| `baseline/run/history.json` | 학습률 유지 경로의 2개 에포크 지표 |
| `step-lr/run/history.json` | 공유한 1에포크와 이후 2개 에포크 지표 |
| 각 버전의 `run/run.json` | 파일 순서, 분할 규모, 설정과 코드 해시 |
| 각 버전의 `run/model.pt` | 마지막 에포크 가중치 |

스크립트가 두 목록의 길이와 첫 값의 일치를 검사한다. 마지막에 출력하는 차이는 기존 설정의 2에포크 검증 MAE에서 같은 시점의 StepLR 검증 MAE를 뺀 값이다. 양수이면 StepLR의 오차가 작다. 합성 예제는 절차 확인용이므로 실제 실험과 차이의 부호도 다를 수 있다.

표 8에는 원래 레이팅 단위인 `origin_mae`와 `val_origin_mae`를 사용한다. `loss`와 `val_loss`는 표준화된 MSE다. 3에포크까지 완료한 경로는 StepLR뿐이다.

<a id="full"></a>
## 3. 실제 13개월 데이터로 재학습

**비용과 저장 공간을 먼저 확인한다.** 다음 명령은 [Lichess 월별 공개 데이터](https://database.lichess.org/)를 수백 GB 내려받고 별도 Parquet 파일을 만든다. curl, 충분한 디스크와 RAM, 장시간 학습할 BF16 지원 GPU 3장과 CUDA 12.8용 PyTorch 실행 환경이 필요하다.

```bash
./scripts/reproduce.sh prepare
CUDA_VISIBLE_DEVICES=0,1,2 ./scripts/reproduce.sh full
```

- 2024년 9·10·12월, 2025년 1~9월과 11월만 시간순으로 사용한다. [선별 및 인코딩 규칙](../origin-data-to-parquet/README.md)을 확인한다.
- `prepare`는 이미 존재하는 `data/parquet/YYYY-MM.parquet`를 건너뛴다. 기존 파일은 같은 변환 규칙으로 완성됐는지 확인한다. `full`은 지정한 13개 파일만 읽는다.
- 전체 행을 연결한 뒤 마지막 5%를 검증에 사용한다. 보고서의 분할은 학습 1,126,292,622게임, 검증 59,278,560게임, DDP 균등 분배를 위해 학습 끝에서 제외한 1게임이다. 파일 개수가 같아도 내용이나 순서가 바뀌면 검증 구간이 달라진다.
- PyTorch 2.10.0, DDP 3개 프로세스, BF16, GPU당 512게임, 전체 배치 1,536, 시드 42, 셔플 버퍼 4,096, 미리 읽기 3배치, Numba 복원기를 사용한다. 주 실험의 에포크당 갱신 횟수는 733,264회다.
- GPU 연산과 입력 자료의 차이로 수치가 달라질 수 있다. 체크포인트 재개 시 원본 파일 위치, 크기, 수정 시각과 실행 설정을 유지한다. 스크립트를 다시 실행하면 새 실행 폴더를 만든다. 중단된 이전 실행을 자동으로 이어가지는 않는다.

## 4. 다른 실험과의 구분

경기 유형 실험은 위 13개 중 마지막 2025년 11월을 뺀 12개 파일을 사용했다. 보드 전용 모델(702e8e3)과 경기 유형 추가 모델(0332e4c)을 각각 1에포크 학습했다. 후속 23개월 실험은 2024년 9월부터 2026년 8월 중 2024년 11월을 제외하고 초기 학습률 0.00005로 새로 시작했다. 위 스크립트는 표 8의 두 경로만 자동화한다.

일반적인 단일 파일 변환과 RoPE 모델 학습은 [파이프라인 안내](PIPELINE.md)를 참고한다.
