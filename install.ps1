#Requires -Version 5.1

# Every app and feature starts on. -Minimal starts a machine that wasn't set up yet with them
# all off, for 'deskconn setup' to turn on what it should serve:
#   & ([scriptblock]::Create((irm https://get.deskconn.com/install.ps1))) -Minimal
param([switch]$Minimal)

$ErrorActionPreference = 'Stop'

$Repo        = 'xconnio/deskconn'
$ServiceName = 'DeskConn'
$InstallDir  = "$env:LOCALAPPDATA\deskconn"
$BinDir      = "$InstallDir\bin"
$ExecDir     = "$InstallDir\exec"

New-Item -ItemType Directory -Force -Path $BinDir, $ExecDir | Out-Null

$Arch = $env:PROCESSOR_ARCHITECTURE
if ($Arch -eq 'x86' -and $env:PROCESSOR_ARCHITEW6432) {
    $Arch = $env:PROCESSOR_ARCHITEW6432
}

switch ($Arch) {
    'AMD64' { $GoArch = 'amd64' }
    default {
        Write-Error "Unsupported architecture: $Arch. DeskConn requires Windows amd64."
        exit 1
    }
}

Write-Host "Resolving latest release..."
$release = Invoke-RestMethod -Uri "https://api.github.com/repos/$Repo/releases/latest"
$Version = $release.tag_name
if (-not $Version) {
    Write-Error "Failed to determine latest release version."
    exit 1
}

$VersionNoV = $Version.TrimStart('v')
$Archive     = "deskconn_${VersionNoV}_windows_${GoArch}.zip"
$DownloadUrl = "https://github.com/$Repo/releases/download/$Version/$Archive"

$TmpDir = Join-Path ([System.IO.Path]::GetTempPath()) ([System.IO.Path]::GetRandomFileName())
New-Item -ItemType Directory -Force -Path $TmpDir | Out-Null

try {
    $ArchivePath = Join-Path $TmpDir $Archive
    Write-Host "Downloading $Archive from $DownloadUrl..."
    Invoke-WebRequest -Uri $DownloadUrl -OutFile $ArchivePath

    Write-Host "Extracting archive..."
    Expand-Archive -Path $ArchivePath -DestinationPath $TmpDir -Force

    # One binary: the CLI, and with "serve managed" the user daemon.
    $DeskconnExe = Join-Path $TmpDir 'deskconn.exe'
    if (-not (Test-Path $DeskconnExe)) {
        Write-Error "Release archive does not contain the deskconn binary."
        exit 1
    }

    # On an upgrade, deskconn.exe may already be running under the scheduled task from a
    # previous install - Windows locks a running exe, so it must be stopped before it can
    # be overwritten. (Stop-ScheduledTask doesn't kill the process; the task's registered
    # action just re-launches the exe, so the running instance is what actually holds the
    # file open.)
    if (Get-ScheduledTask -TaskName $ServiceName -ErrorAction SilentlyContinue) {
        Write-Host "Stopping existing $ServiceName task before upgrade..."
        Stop-ScheduledTask -TaskName $ServiceName -ErrorAction SilentlyContinue
        Get-Process -Name deskconn -ErrorAction SilentlyContinue | Stop-Process -Force -ErrorAction SilentlyContinue
        Start-Sleep -Seconds 1
    }

    # 'desk' is reserved by Windows for Display Settings (desk.cpl) and can't be safely
    # overridden, so the CLI is installed here as 'deskconn.exe' instead - never as
    # 'desk.exe', which would shadow it on PATH. The daemon runs its own copy from
    # ExecDir rather than depending on PATH.
    Copy-Item $DeskconnExe (Join-Path $BinDir 'deskconn.exe') -Force
    Copy-Item $DeskconnExe (Join-Path $ExecDir 'deskconn.exe') -Force

    # The TUN driver for "deskconn vpn", loaded from next to whichever exe the helper runs as.
    $WintunDll = Join-Path $TmpDir 'wintun.dll'
    if (-not (Test-Path $WintunDll)) {
        Write-Error "Release archive does not contain wintun.dll."
        exit 1
    }
    Copy-Item $WintunDll (Join-Path $BinDir 'wintun.dll') -Force
    Copy-Item $WintunDll (Join-Path $ExecDir 'wintun.dll') -Force
} finally {
    Remove-Item -Recurse -Force $TmpDir -ErrorAction SilentlyContinue
}

Write-Host "Installed deskconn $Version"
Write-Host "Use 'deskconn' on Windows - 'desk' is reserved by Windows for Display Settings (desk.cpl) and can't be safely overridden."

$userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
$pathEntries = @()
if ($userPath) { $pathEntries = $userPath -split ';' }
if ($pathEntries -notcontains $BinDir) {
    Write-Host "Adding $BinDir to PATH..."
    $newPath = $BinDir
    if ($userPath) { $newPath = "$userPath;$BinDir" }
    [Environment]::SetEnvironmentVariable('Path', $newPath, 'User')
    $env:Path = "$env:Path;$BinDir"
    Write-Host "  Restart your terminal for the PATH change to take effect."
}

# The user daemon needs the installing user's own session (HKCU, LockWorkStation, etc.),
# not a system-wide account, so it runs as a per-user scheduled task that starts at
# logon - the Windows equivalent of "systemctl --user" on Linux, rather than a
# LocalSystem Windows service.
Write-Host "Setting up scheduled task for $ServiceName..."

$UserId = "$env:USERDOMAIN\$env:USERNAME"

$Action = New-ScheduledTaskAction -Execute (Join-Path $ExecDir 'deskconn.exe') `
    -Argument 'serve managed' -WorkingDirectory $ExecDir
$Trigger = New-ScheduledTaskTrigger -AtLogOn -User $UserId
$Principal = New-ScheduledTaskPrincipal -UserId $UserId -LogonType Interactive -RunLevel Limited
$Settings = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries `
    -StartWhenAvailable -RestartCount 999 -RestartInterval (New-TimeSpan -Minutes 1) `
    -ExecutionTimeLimit ([TimeSpan]::Zero)

if (Get-ScheduledTask -TaskName $ServiceName -ErrorAction SilentlyContinue) {
    Write-Host "Task exists. Stopping..."
    Stop-ScheduledTask -TaskName $ServiceName -ErrorAction SilentlyContinue
}

Register-ScheduledTask -TaskName $ServiceName -Action $Action -Trigger $Trigger `
    -Principal $Principal -Settings $Settings -Force | Out-Null

# The trigger only fires on future logons; start it now so the daemon is running
# immediately after install, in this same logon session.
Start-ScheduledTask -TaskName $ServiceName

Write-Host "Scheduled task $ServiceName installed and started - deskconn will run in your session at logon!"

# deskconn serves every app and feature unless told otherwise: -Minimal turns them all off
# on a machine that wasn't set up yet.
Write-Host ""
if ($Minimal) {
    & (Join-Path $BinDir 'deskconn.exe') setup --none --if-needed
    if ($LASTEXITCODE -ne 0) {
        Write-Host "To serve nothing until you choose, run 'deskconn setup --none', then 'deskconn setup' to choose."
    }
} else {
    Write-Host "Run 'deskconn setup' to choose what this machine serves."
}
