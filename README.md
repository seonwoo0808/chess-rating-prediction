# 체스 기보로 백과 흑의 레이팅 예측하기

한 경기에서 기물 배치와 남은 시간이 변화하는 과정을 읽고 두 플레이어의 Lichess 레이팅을 추정한다. Go로 압축 기보를 Parquet으로 변환하고, Python과 PyTorch로 보드를 복원해 CNN–Transformer를 학습한다.

## 보고서 실험 재현

**[실험 재현 안내](docs/REPRODUCE.md)** 에 코드 버전, 환경, 데이터 선정 기준과 출력 확인 방법을 정리했다. 아래는 실제 대국을 다운로드하지 않고 합성 기보 6건으로 학습 절차를 확인하는 방법이다.

Git, Bash, tar, Python 3, uv, Go 1.25.1 이상, zstd를 준비한다.

```bash
git clone https://github.com/seonwoo0808/chess-rating-prediction.git
cd chess-rating-prediction
./scripts/reproduce.sh sample
```

| 실행 경로 | 확인할 내용 |
|---|---|
| `./scripts/reproduce.sh sample` | 보고서 표 8과 같은 모델에서 1에포크 상태를 공유해 학습률 유지와 StepLR 비교 |
| `./scripts/run_example.sh` | 후속 RoPE 모델의 변환·학습·저장 및 재평가 |
| [13개월 전체 재현](docs/REPRODUCE.md#full) | 대용량 원본 준비 및 GPU 3장으로 재학습 |

## 후속 RoPE 모델을 CPU에서 실행하기

macOS 또는 Linux에서 Bash, Go 1.25.1 이상, uv, zstd가 필요하다. 실제 월별 다운로드에는 curl도 사용한다. 첫 실행에는 의존성을 받을 인터넷 연결과 여유 디스크 공간이 필요하다. uv가 Python 3.12.12와 잠금 파일의 패키지를 설치한다. Linux에서는 CPU로 실행해도 CUDA 지원 PyTorch 패키지가 설치된다.

저장소 최상위 폴더에서 다음 명령을 실행한다.

```bash
./scripts/run_example.sh
```

[직접 만든 예시 기보 6건](examples/sample.pgn)을 압축하고 실제 변환기로 읽는다. 대국 유형과 평균 레이팅을 확인한 뒤 앞 4건으로 CPU에서 1에포크 학습하고 나머지 2건으로 검증한다. 마지막에 저장된 가중치를 다시 읽어 같은 검증 구간을 평가한다. 예시 레이팅과 종료 결과는 실행 확인용으로 임의 지정했다.

실행할 때마다 별도의 `outputs/demo.*` 폴더를 만든다. 예시 실행은 월별 데이터 다운로드를 하지 않는다.

## 데이터 처리 순서

```mermaid
flowchart TD
    A["Lichess 월별 PGN.zst 또는 합성 예시"] --> B["스트리밍 압축 해제와 대국 선별"]
    B --> C["Go · 이동과 시계 기록을 Parquet 한 행에 저장"]
    C --> D["Python · 파일 순서대로 학습 및 검증 구간 분리"]
    D --> E["최대 128반수의 보드와 시계 복원"]
    E --> F["CNN 국면 특징과 시계 벡터 결합"]
    F --> G["RoPE Transformer와 마스킹 평균"]
    G --> H["백과 흑 레이팅 예측"]
    H --> I["학습 구간에서 가중치 갱신"]
    H --> J["검증 구간에서 평균절대오차 계산"]
```

## 코드와 문서

| 작업 | 시작할 파일 |
|---|---|
| 월별 데이터 다운로드부터 학습까지 | [단계별 실행 안내](docs/PIPELINE.md) · [다운로드](download/month.sh) |
| 기보 선별, 이동 인코딩, 병렬 처리 | [Go 변환기와 스키마](origin-data-to-parquet/README.md) |
| Parquet 기초 통계 | [요약 스크립트](analysis/summary.py) |
| 모델 입력과 설계 이유 | [구조 설명](docs/ARCHITECTURE.md) · [모델 코드](train/src/train/models/rating.py) |
| 학습, DDP, 체크포인트 재개 | [PyTorch 사용법](train/README.md) · [학습 루프](train/src/train/engine.py) |
| 저장된 모델 재평가 | [검증 스크립트](evaluation/evaluate.py) · [두 체크포인트 비교](train/check_checkpoints.py) |

## 테스트

```bash
(cd origin-data-to-parquet && go test ./...)
(cd train && uv sync --locked && .venv/bin/python -m unittest discover -s tests)
```

분산 테스트는 로컬 프로세스 사이의 통신이 필요하다. 테스트와 예시 실행에 GPU는 필요하지 않다. 데이터, 가중치, 로그, 실험 결과는 Git 추적 대상에서 제외한다.
