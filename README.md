# PERFECTDARK-
PERFECTDARKのブランチ

## PD Unity RAM v0.1.0（試験版）

Perfect Dark の Unity キャッシュ用に、Windows 上に一時的な RAM ドライブを作成する外部ツールです。PD 本体は含みません。

**[Windows x64 版をダウンロード（ZIP）](https://raw.githubusercontent.com/djnagodjango1000-glitch/PERFECTDARK-/v0.1.0/downloads/PD-Unity-RAM-win-x64.zip)** · [リリース情報](https://github.com/djnagodjango1000-glitch/PERFECTDARK-/releases/tag/v0.1.0) · [日本語の手順](unity-helper/README.ja.md)

**ドライブを閉じると、未完了のダウンロードを含む RAM 内のデータがすべて消えます。** 通常のダウンロード先は変更せず、再開が必要なデータのない環境で試してください。

- Windows 10/11 x64、[WinFsp](https://winfsp.dev/rel/)、空き物理メモリ 6 GiB 以上が必要です。
- EXE は未署名です。メモリ内のファイル操作は Linux 上でテストしました。Windows 実機でのマウント、PD との互換性、性能改善は未確認です。
- ZIP の SHA-256 は `6a696f3aec84142d6c59de75219af221c081a47217b453b9760ddb836a52d929` です。

[ソースコードとテスト](unity-helper/) はリポジトリの `unity-helper`、配布 ZIP の `src` にあります。
