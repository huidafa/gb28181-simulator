@echo off
REM GB28181 Camera Simulator Release Build Script
REM Build executables for Windows(x86_64), Linux(aarch64), Linux(x86_64)

echo ========================================
echo GB28181 Camera Simulator Release Build Script
echo ========================================

REM Set project information
set PROJECT_NAME=gb28181-simulator
set BUILD_DIR=build
set PACKAGE_DIR=package\gb28181-simulator-package

echo.
echo Cleaning old build files...
if exist %BUILD_DIR% rmdir /s /q %BUILD_DIR%
mkdir %BUILD_DIR%

echo.
echo Starting to build release versions for all platforms...

REM Build Windows x86_64 version
echo.
echo [1/3] Building Windows x86_64 version...
set GOOS=windows
set GOARCH=amd64
set CGO_ENABLED=0
go build -ldflags="-w -s" -o %BUILD_DIR%\%PROJECT_NAME%-windows-amd64.exe ./cmd
if %errorlevel% neq 0 (
    echo Error: Windows version build failed
    exit /b 1
)
echo Windows x86_64 version build completed

REM Build Linux aarch64 version
echo.
echo [2/3] Building Linux aarch64 version...
set GOOS=linux
set GOARCH=arm64
set CGO_ENABLED=0
go build -ldflags="-w -s" -o %BUILD_DIR%\%PROJECT_NAME%-linux-arm64 ./cmd
if %errorlevel% neq 0 (
    echo Error: Linux aarch64 version build failed
    exit /b 1
)
echo Linux aarch64 version build completed

REM Build Linux x86_64 version
echo.
echo [3/3] Building Linux x86_64 version...
set GOOS=linux
set GOARCH=amd64
set CGO_ENABLED=0
go build -ldflags="-w -s" -o %BUILD_DIR%\%PROJECT_NAME%-linux-amd64 ./cmd
if %errorlevel% neq 0 (
    echo Error: Linux x86_64 version build failed
    exit /b 1
)
echo Linux x86_64 version build completed

echo.
echo All platform versions built successfully!

echo.
echo Copying files to package directory...
REM Ensure package directory exists
if not exist %PACKAGE_DIR% mkdir %PACKAGE_DIR%

REM Copy Windows version
echo Copying Windows version...
copy /Y %BUILD_DIR%\%PROJECT_NAME%-windows-amd64.exe %PACKAGE_DIR%\%PROJECT_NAME%.exe

REM Copy Linux versions
echo Copying Linux versions...
copy /Y %BUILD_DIR%\%PROJECT_NAME%-linux-amd64 %PACKAGE_DIR%\%PROJECT_NAME%-linux-amd64
copy /Y %BUILD_DIR%\%PROJECT_NAME%-linux-arm64 %PACKAGE_DIR%\%PROJECT_NAME%-linux-arm64

REM Copy documentation and startup script if they exist
echo Copying documentation and startup files...
if exist %PACKAGE_DIR%\start.bat copy /Y %PACKAGE_DIR%\start.bat %PACKAGE_DIR%\start.bat
if exist %PACKAGE_DIR%\README.md copy /Y %PACKAGE_DIR%\README.md %PACKAGE_DIR%\README.md

echo.
echo Build and packaging completed!
echo.
echo Build file locations:
echo   - Windows x86_64: %BUILD_DIR%\%PROJECT_NAME%-windows-amd64.exe
echo   - Linux x86_64:   %BUILD_DIR%\%PROJECT_NAME%-linux-amd64
echo   - Linux aarch64:  %BUILD_DIR%\%PROJECT_NAME%-linux-arm64
echo.
echo Package file locations:
echo   - Windows version copied to: %PACKAGE_DIR%\%PROJECT_NAME%.exe
echo   - Linux versions copied to:   %PACKAGE_DIR%\%PROJECT_NAME%-linux-amd64 and %PACKAGE_DIR%\%PROJECT_NAME%-linux-arm64
echo.
echo You can directly run %PACKAGE_DIR%\start.bat to start the program
echo.

pause