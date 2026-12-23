param([string]$Destination, [switch]$NoShortcut, [switch]$NoLaunch)
Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'
Add-Type -AssemblyName System.Windows.Forms
$payload = Join-Path $PSScriptRoot 'payload'
$default = Join-Path $env:LOCALAPPDATA 'Programs\TTG IDE'
$selectedByDialog = -not $Destination
if ($selectedByDialog) {
    $dialog = [Windows.Forms.FolderBrowserDialog]::new()
    $dialog.Description = 'Chọn thư mục cài đặt TTG IDE'
    $dialog.SelectedPath = $default
    if ($dialog.ShowDialog() -ne [Windows.Forms.DialogResult]::OK) { return }
    $Destination = $dialog.SelectedPath
}
if (-not [IO.Path]::IsPathRooted($Destination) -or $Destination.StartsWith('\\')) { throw 'Chọn đường dẫn tuyệt đối trên ổ đĩa cục bộ.' }
$target = [IO.Path]::GetFullPath($Destination)
if ($target -eq [IO.Path]::GetPathRoot($target)) { throw 'Chọn thư mục con, không chọn gốc ổ đĩa.' }
$sourceRoot = [IO.Path]::GetFullPath($PSScriptRoot).TrimEnd('\')
if ($target -eq $sourceRoot -or $target.StartsWith($sourceRoot+'\',[StringComparison]::OrdinalIgnoreCase)) { throw 'Chọn thư mục khác thư mục chứa bộ cài.' }
$exe = Join-Path $target 'TTG-IDE.exe'
if ((Test-Path -LiteralPath $target) -and (Get-ChildItem -LiteralPath $target -Force | Select-Object -First 1)) {
    throw 'Chọn một thư mục trống để cài đặt.'
}
if (-not (Test-Path -LiteralPath (Join-Path $payload 'TTG-IDE.exe') -PathType Leaf)) { throw 'Thiếu payload. Giải nén toàn bộ trước khi cài.' }
New-Item -ItemType Directory -Path $target -Force | Out-Null
$items = @('TTG-IDE.exe','LanguageServers','NodeRuntime')
if (Test-Path -LiteralPath (Join-Path $payload 'WebView2') -PathType Container) { $items += 'WebView2' }
foreach ($item in $items) {
    Copy-Item -LiteralPath (Join-Path $payload $item) -Destination $target -Recurse
}
if (-not $NoShortcut) {
    $programs = [Environment]::GetFolderPath('Programs')
    $shell = New-Object -ComObject WScript.Shell
    $shortcut = $shell.CreateShortcut((Join-Path $programs 'TTG IDE.lnk'))
    $shortcut.TargetPath = $exe
    $shortcut.WorkingDirectory = $target
    $shortcut.IconLocation = "$exe,0"
    $shortcut.Save()
}
if ($selectedByDialog) {
    [Windows.Forms.MessageBox]::Show("Đã cài TTG IDE vào $target",'TTG IDE') | Out-Null
}
if (-not $NoLaunch) { Start-Process -FilePath $exe -WorkingDirectory $target }
