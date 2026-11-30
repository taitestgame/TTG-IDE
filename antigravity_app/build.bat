@echo off
setlocal enabledelayedexpansion

echo [0/2] Dang kiem tra va dung tien trinh ttgide.exe dang chay...
taskkill /F /IM ttgide.exe >nul 2>&1
timeout /t 1 /nobreak >nul 2>&1

set "PATH=C:\Program Files\Go\bin;C:\Users\taitestg\go\bin;%PATH%"
cd /d "C:\python\anchuyennganh\TTG-IDE\antigravity_app"

echo [1/2] Build Frontend (Vite + TypeScript)...
cd frontend
call npm run build
if %ERRORLEVEL% neq 0 (
    echo.
    echo ========================================================
    echo [ERROR] Frontend build that bai!
    echo ========================================================
    pause
    exit /b %ERRORLEVEL%
)
cd ..

echo [2/2] Build Wails Desktop Application...
call "C:\Users\taitestg\go\bin\wails.exe" build -s
if %ERRORLEVEL% neq 0 (
    echo [Fallback] Thu bien dich truc tiep bang go build voi tags desktop,production...
    "C:\Program Files\Go\bin\go.exe" build -tags "desktop,production" -ldflags "-w -s -H windowsgui" -o build/bin/ttgide.exe .
    if %ERRORLEVEL% neq 0 (
        echo.
        echo ========================================================
        echo [ERROR] Build backend that bai!
        echo ========================================================
        pause
        exit /b 1
    )
)

echo.
echo [3/3] Dong bo file thuc thi ttgide.exe ra thu muc goc...
if exist "build\bin\ttgide.exe" (
    copy /y "build\bin\ttgide.exe" "ttgide.exe" >nul 2>&1
    copy /y "build\bin\ttgide.exe" "..\ttgide.exe" >nul 2>&1
)

echo.
echo ========================================================
echo BUILD THANH CONG! File chay tai:
echo - C:\python\anchuyennganh\TTG-IDE\antigravity_app\build\bin\ttgide.exe
echo - C:\python\anchuyennganh\TTG-IDE\ttgide.exe
echo ========================================================
