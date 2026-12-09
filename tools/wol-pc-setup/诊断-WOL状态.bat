@echo off
rem WOL 状态诊断（只读，不改任何设置）
set WOLSETUP_MODE=diag
start "" "%~dp0wol-pc-setup.exe"
