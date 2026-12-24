# SSH-Desk

ssh로 접속한 리눅스 서버의 터미널 안에서 GUI OS처럼 쓰는 TUI 데스크톱 환경입니다. 실행 파일 이름은 `tuidesk`입니다.

<p align="center">
  <img src="docs/images/demo.svg" width="760" alt="ssh로 접속한 서버에서 tuidesk를 실행하면 터미널 안에 데스크톱이 뜨고, 마우스로 폴더를 열어 nginx.conf를 편집기로 여는 과정">
</p>

마우스로 창을 옮기고, 폴더를 더블클릭해 열고, 설정 파일을 내장 편집기로 고칩니다. 모든 마우스 동작에는 키보드 대체 수단이 있습니다. 정적 바이너리 하나로 동작하고 외부 네트워크를 쓰지 않아서 폐쇄망 서버에 반입해 쓸 수 있습니다.

## 빌드와 실행

Go가 필요합니다.

```bash
git clone https://github.com/ysh038/SSH-Desk
cd SSH-Desk
make tuidesk-linux
```

`dist/`에 만들어진 `tuidesk-linux-amd64` 또는 `tuidesk-linux-arm64`를 서버로 옮겨 실행합니다. 설치 스크립트가 들어 있는 패키지는 `make package`로 만듭니다.

| 키 | 동작 |
|---|---|
| F9 | 메뉴 |
| F6 | 다음 창 |
| F1 | 도움말 |
| Ctrl+Q | 종료 |

## 문서

- [기획서](docs/SPEC.md)
- [키보드와 마우스 점검표](docs/keyboard.md)
- [터미널 호환성](docs/compat-matrix.md)

라이선스는 [MIT](LICENSE)이며, 포함된 모듈의 라이선스는 [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)에 있습니다.
