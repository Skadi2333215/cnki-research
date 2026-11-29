@echo off
cd /d "%~dp0"
python -c "import playwright, openpyxl" >nul 2>&1
if errorlevel 1 python -m pip install -r requirements.txt
if errorlevel 1 goto failed
python app.py
if not errorlevel 1 exit /b 0
:failed
pause
