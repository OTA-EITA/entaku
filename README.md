# 円卓 (entaku)

Ask one question, and several AI agent CLIs (Claude Code, Codex, Gemini) answer it, discuss it with each other and report where they agree and disagree. The screen and prompts are in Japanese.

1つの質問に、複数の AI エージェントが答えます。そのあと互いの発言を読み合って議論し、最後に「一致した点」と「割れた点」をまとめます。

![円卓の画面](docs/screen.png)

## 入れ方

[Releases](https://github.com/OTA-EITA/entaku/releases) から、OS に合うファイルを1つ選びます。ほかに入れるものは、下の「席」にある AI の CLI だけです。

| OS | ファイル | 入れ方 |
| --- | --- | --- |
| Windows | `entaku-*-windows-amd64.zip` | 展開して `entaku.exe` をダブルクリック |
| macOS | `entaku-*-macos.pkg` | 開いて入れ、ターミナルで `entaku` |
| Ubuntu・Debian | `entaku_*_amd64.deb` | `sudo apt install ./entaku_*_amd64.deb` のあと `entaku` |
| ほかの Linux | `entaku-*-linux-amd64.tar.gz` | 展開して `./entaku` |

ARM の Windows と Linux は `arm64` と付いたほうを使います。どのファイルも署名していないので、Windows と macOS では初めて開くときに警告が出ます。

Go があるなら `go install github.com/OTA-EITA/entaku@latest` でも入ります。

## 使い方

```sh
entaku                         # 画面を開く
entaku "質問"                   # ターミナルだけで聞く
entaku "質問" --seats opus,codex --rounds 3
entaku --help                  # 座れる席の一覧
```

- 質問に `@codex` のように書くと、その席だけに聞けます
- 続けて質問すると、直近3回の結論を踏まえて答えます
- 「＋ 新しい会議」で会議を増やせます。同時に3つまで進められ、席・役割・話の流れは会議ごとに別です
- 会議の記録は、新しいものから20件までブラウザの中に残ります。`×` で消えます
- 席ごとに「費用に厳しい経理」のような役割を持たせられます

## 席

手元に入っている CLI を、そのログインのまま使います。API キーは要りません。使った分は、それぞれの契約の利用枠に入ります。

| 席 | 要るもの | 実機での確認 |
| --- | --- | --- |
| `opus` `sonnet` `haiku` | Claude Code | 済み |
| `codex` | Codex CLI と `codex login` | まだ |
| `gemini` | Gemini CLI とログイン | まだ |

ほかの CLI は `entaku.config.json` で足せます。質問は標準入力で渡り、標準出力がそのまま発言になります。

```json
{ "agents": [{ "id": "local", "name": "手元のモデル", "command": ["ollama", "run", "gemma3"] }] }
```

## 議論の進み方

1. 全員が、互いの答えを見ずに同時に答える
2. 順番に、それまでの発言を読んで応じる。最後に「賛成・一部賛成・反対」を示す
3. 全員が賛成するか、決めた周の数に達したら終わる
4. 書記の席が結論をまとめる

途中で1席が落ちても、残りで続けます。

## 気をつけること

- 質問と発言は、座っている全部の会社のサービスに送られます
- 席は空のフォルダで動きます。Claude は道具なし、Codex は読み取り専用、Gemini は計画モードで呼びます。設定ファイルで足した CLI の権限は制限しません
- 画面はこのパソコンからしか開けません
- 全員が一致しても、正しいとは限りません

## 作る

Go 1.25 以上が要ります。依存パッケージはありません。

```sh
go run .                       # そのまま動かす
go test ./...                  # テスト
python3 package.py 0.2.0       # dist/ に全部の OS のパッケージを作る（macOS の上で）
```

## ライセンス

[MIT](LICENSE)
