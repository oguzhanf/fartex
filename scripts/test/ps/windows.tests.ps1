# Runs install.ps1 end to end on a Windows host, harmlessly:
#  - the release comes from a fake server on 127.0.0.1 (see run.sh),
#  - FARTEX_INSTALL_DIR points into a temporary folder that is deleted at the end,
#  - every run uses -NoRun -NoPath, so the user PATH is never touched,
#  - before and after, the test compares the user PATH, the registry value HKCU\Environment\Path,
#    the execution policies, %LOCALAPPDATA%\Programs and the fartex-* folders in %TEMP%.
# Run it under each engine: powershell.exe (5.1) and pwsh.exe (7).
param(
    [Parameter(Mandatory)][string]$Base,
    [Parameter(Mandatory)][string]$Script,
    [string]$ProxyUrl,
    [switch]$ProcessBypass   # adds -ExecutionPolicy Bypass for the child process only (never persisted)
)
Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'
$engine = (Get-Process -Id $PID).Path
$failed = 0; $ran = 0
$work = Join-Path ([IO.Path]::GetTempPath()) ('fxinst-win-' + [Guid]::NewGuid().ToString('N'))
[void][IO.Directory]::CreateDirectory($work)
$asset = 'fartex-windows-amd64.exe'
Write-Output "Engine: $engine, PowerShell $($PSVersionTable.PSVersion)"

function Get-HostState {
    [pscustomobject]@{
        UserPath = [Environment]::GetEnvironmentVariable('Path', 'User')
        RegPath  = (Get-ItemProperty -LiteralPath 'HKCU:\Environment' -Name Path -ErrorAction SilentlyContinue | ForEach-Object { $_.Path })
        Policy   = (Get-ExecutionPolicy -List | Out-String)
        Programs = @(Get-ChildItem -LiteralPath (Join-Path $env:LOCALAPPDATA 'Programs') -Force -ErrorAction SilentlyContinue | ForEach-Object { $_.FullName }) -join '|'
        Temp     = @(Get-ChildItem -LiteralPath ([IO.Path]::GetTempPath()) -Directory -Filter 'fartex-*' -ErrorAction SilentlyContinue | ForEach-Object { $_.FullName }) -join '|'
    }
}
$stateBefore = Get-HostState
# Stand-in for transport tests only. installer-trust.sh uses real minisign.
$originalPath = $env:PATH
$env:PATH = "$work;$originalPath"
$verifier = Join-Path $work 'minisign.cmd'
# Read the comment from the selected release so a wrong URL cannot pass by
# echoing the requested tag. The transport fixture uses -V -H -Q -m FILE -x SIG.
$verifierCommand = '@type "%~7"'
[IO.File]::WriteAllText($verifier, $verifierCommand)

function Get-ProxyHitCount {
    try { [int]((& docker exec fxinst-srv sh -c 'cat /state/proxy-hits 2>/dev/null | wc -l') | Select-Object -First 1) } catch { -1 }
}

# Runs install.ps1 in a child engine. Returns exit code and output.
function Invoke-Install([string[]]$Arguments, [string]$Release = 'good', [string]$InstallDir, [string]$BaseOverride) {
    $env:FARTEX_INSTALL_DIR = $InstallDir
    $env:FARTEX_RELEASE_BASE = if ($BaseOverride) { $BaseOverride } else { "$Base/$Release" }
    try {
        $extra = if ($ProcessBypass) { @('-ExecutionPolicy', 'Bypass') } else { @() }
        $out = & $engine -NoProfile @extra -File $Script @Arguments 2>&1 | Out-String
        [pscustomobject]@{ Code = $LASTEXITCODE; Output = $out }
    }
    finally { Remove-Item Env:FARTEX_INSTALL_DIR, Env:FARTEX_RELEASE_BASE -ErrorAction SilentlyContinue }
}
function Test-Case([string]$Name, [scriptblock]$Body) {
    $script:ran++
    try { & $Body; Write-Output "PASS $Name" }
    catch { $script:failed++; Write-Output "FAIL $Name : $($_.Exception.Message)" }
}
function Assert-True($Condition, [string]$Message) { if (-not $Condition) { throw $Message } }
function Get-NewDirPath { Join-Path $work ([Guid]::NewGuid().ToString('N')) }
function Get-Sha([string]$Path) { (Get-FileHash -LiteralPath $Path -Algorithm SHA256).Hash.ToLowerInvariant() }
function Get-ServedSha([string]$Release, [string]$Dir = 'latest/download') {
    $wc = [Net.WebClient]::new()
    try { $text = $wc.DownloadString("$Base/$Release/$Dir/SHA256SUMS") } finally { $wc.Dispose() }
    $line = $text -split "`n" | Where-Object { $_ -match [Regex]::Escape($asset) + '\s*$' } | Select-Object -First 1
    ($line -split '\s+')[0].ToLowerInvariant()
}
$common = @('-NoRun', '-NoPath')
function Assert-NothingInstalled($Dir) {
    Assert-True (-not (Test-Path -LiteralPath (Join-Path $Dir 'fartex.exe'))) 'fartex.exe exists'
    if (Test-Path -LiteralPath $Dir) { Assert-True (@(Get-ChildItem -LiteralPath $Dir -Force).Count -eq 0) "leftovers: $((Get-ChildItem -LiteralPath $Dir -Force).Name -join ',')" }
}

Test-Case 'happy path installs the verified launcher and leaves no temp folder' {
    $d = Get-NewDirPath
    $r = Invoke-Install $common -InstallDir $d
    Assert-True ($r.Output -match '(?s)0\.1\.0.*1700000000.*Installed ') 'verified release details missing before installation'
    Assert-True ($r.Code -eq 0) "exit $($r.Code): $($r.Output)"
    $exe = Join-Path $d 'fartex.exe'
    Assert-True (Test-Path -LiteralPath $exe) 'fartex.exe missing'
    Assert-True ((Get-Sha $exe) -eq (Get-ServedSha 'good')) 'installed hash differs from SHA256SUMS'
    Assert-True (@(Get-ChildItem -LiteralPath $d -Force).Count -eq 1) 'extra files in install folder'
}
Test-Case 'the first download sees a private empty directory' {
    # Intercept the first request in a temporary copy before it writes anything.
    $original = $Script
    $probe = @'
        $security = Get-Acl -LiteralPath $temporaryDirectory
        $rules = @($security.GetAccessRules($true, $true, [Security.Principal.SecurityIdentifier]))
        $sid = [Security.Principal.WindowsIdentity]::GetCurrent().User
        if (-not $security.AreAccessRulesProtected -or $rules.Count -ne 1 -or
            $rules[0].IdentityReference -ne $sid -or $rules[0].AccessControlType -ne 'Allow' -or
            $rules[0].FileSystemRights -ne 'FullControl' -or
            @(Get-ChildItem -Force -LiteralPath $temporaryDirectory).Count -ne 0) { exit 91 }
        exit 90
'@
    try {
        $source = [IO.File]::ReadAllText($original)
        $offset = $source.IndexOf('Save-ReleaseAsset -Uri ')
        Assert-True ($offset -gt 0) 'first download not found'
        $Script = Join-Path $work 'acl-probe.ps1'
        [IO.File]::WriteAllText($Script, $source.Insert($offset, $probe + "`r`n"))
        $r = Invoke-Install $common -InstallDir (Get-NewDirPath)
        Assert-True ($r.Code -eq 90) "first download ACL check failed with exit $($r.Code)"
    }
    finally { $Script = $original }
}
Test-Case 'pinned version installs that release' {
    $d = Get-NewDirPath
    $r = Invoke-Install ($common + @('-Version', 'v0.0.1')) -InstallDir $d
    Assert-True ($r.Code -eq 0) "exit $($r.Code): $($r.Output)"
    Assert-True ((Get-Sha (Join-Path $d 'fartex.exe')) -eq (Get-ServedSha 'good' 'download/v0.0.1')) 'wrong release'
}
Test-Case 're-run replaces the launcher' {
    $d = Get-NewDirPath
    $r = Invoke-Install ($common + @('-Version', 'v0.0.1')) -InstallDir $d
    Assert-True ($r.Code -eq 0) "first run exit $($r.Code)"
    $r = Invoke-Install $common -InstallDir $d
    Assert-True ($r.Code -eq 0) "second run exit $($r.Code): $($r.Output)"
    Assert-True ((Get-Sha (Join-Path $d 'fartex.exe')) -eq (Get-ServedSha 'good')) 'not replaced'
    Assert-True (@(Get-ChildItem -LiteralPath $d -Force).Count -eq 1) 'extra files in install folder'
}
Test-Case 'tampered launcher gives exit 4 and nothing installed' {
    $d = Get-NewDirPath; $r = Invoke-Install $common -Release tampered -InstallDir $d
    Assert-True ($r.Code -eq 4) "exit $($r.Code): $($r.Output)"; Assert-NothingInstalled $d
}
Test-Case 'missing launcher gives exit 3' {
    $d = Get-NewDirPath; $r = Invoke-Install $common -Release missing -InstallDir $d
    Assert-True ($r.Code -eq 3) "exit $($r.Code): $($r.Output)"; Assert-NothingInstalled $d
}
Test-Case 'missing signature file gives exit 3' {
    $d = Get-NewDirPath; $r = Invoke-Install $common -Release nosig -InstallDir $d
    Assert-True ($r.Code -eq 3) "exit $($r.Code)"; Assert-NothingInstalled $d
}
Test-Case 'unknown version gives exit 3' {
    $d = Get-NewDirPath; $r = Invoke-Install ($common + @('-Version', 'v9.9.9')) -InstallDir $d
    Assert-True ($r.Code -eq 3) "exit $($r.Code)"; Assert-NothingInstalled $d
}
Test-Case 'empty launcher gives exit 3' {
    $d = Get-NewDirPath; $r = Invoke-Install $common -Release empty -InstallDir $d
    Assert-True ($r.Code -eq 3) "exit $($r.Code): $($r.Output)"; Assert-NothingInstalled $d
}
Test-Case 'crafted SHA256SUMS lines give exit 4' {
    foreach ($s in 'dup', 'path', 'substr', 'nosum') {
        $d = Get-NewDirPath; $r = Invoke-Install $common -Release $s -InstallDir $d
        Assert-True ($r.Code -eq 4) "scenario ${s}: exit $($r.Code): $($r.Output)"; Assert-NothingInstalled $d
    }
}
Test-Case 'uppercase hex, star and CRLF manifests are accepted' {
    foreach ($s in 'upper', 'crlf', 'star', 'one') {
        $d = Get-NewDirPath; $r = Invoke-Install $common -Release $s -InstallDir $d
        Assert-True ($r.Code -eq 0) "scenario ${s}: exit $($r.Code): $($r.Output)"
    }
}
Test-Case 'missing minisign stops even with -Yes' {
    $savedPath = $env:PATH
    try {
        $env:PATH = Get-NewDirPath
        $d = Get-NewDirPath
        $r = Invoke-Install ($common + '-Yes') -InstallDir $d
        Assert-True ($r.Code -eq 4) "-Yes exit $($r.Code)"
        Assert-True ($r.Output -match 'minisign -V' -and $r.Output.Contains($asset)) 'missing recovery instructions'
        Assert-NothingInstalled $d
    }
    finally { $env:PATH = $savedPath }
}
Test-Case 'failed verifier stops even with -Yes' {
    try {
        [IO.File]::WriteAllText($verifier, '@exit /b 1')
        $d = Get-NewDirPath
        $r = Invoke-Install ($common + '-Yes') -InstallDir $d
        Assert-True ($r.Code -eq 4) "exit $($r.Code)"
        Assert-NothingInstalled $d
    }
    finally { [IO.File]::WriteAllText($verifier, $verifierCommand) }
}
Test-Case 'non-https bases are refused with exit 3' {
    foreach ($b in 'http://example.com/r', 'http://127.0.0.1.evil.example/r', 'http://127.0.0.1@evil.example/r', 'ftp://127.0.0.1/r', 'foo') {
        $d = Get-NewDirPath; $r = Invoke-Install $common -InstallDir $d -BaseOverride $b
        Assert-True ($r.Code -eq 3) "base ${b}: exit $($r.Code)"; Assert-NothingInstalled $d
    }
}
Test-Case 'redirect to a non-loopback http host is refused' {
    $d = Get-NewDirPath; $r = Invoke-Install $common -InstallDir $d -BaseOverride "$Base/redirevil"
    Assert-True ($r.Code -eq 3) "exit $($r.Code)"; Assert-NothingInstalled $d
}
Test-Case 'unwritable install folder gives exit 5' {
    $blocker = Join-Path $work 'blocker'; [IO.File]::WriteAllText($blocker, 'x')
    $r = Invoke-Install $common -InstallDir (Join-Path $blocker 'sub')
    Assert-True ($r.Code -eq 5) "exit $($r.Code): $($r.Output)"
}
Test-Case 'a relative FARTEX_INSTALL_DIR gives exit 5' {
    $r = Invoke-Install $common -InstallDir 'relative\dir'
    Assert-True ($r.Code -eq 5) "exit $($r.Code): $($r.Output)"
}
Test-Case 'conflicting and invalid options give exit 1' {
    $d = Get-NewDirPath
    $r = Invoke-Install @('-AddToPath', '-NoPath', '-NoRun') -InstallDir $d; Assert-True ($r.Code -eq 1) "conflict: exit $($r.Code)"
    $r = Invoke-Install ($common + @('-Version', '..\x')) -InstallDir $d; Assert-True ($r.Code -eq 1) "version: exit $($r.Code)"
    $r = Invoke-Install ($common + @('-Version', '1.0.0')) -InstallDir $d; Assert-True ($r.Code -eq 1) "version without v: exit $($r.Code)"
    Assert-NothingInstalled $d
}
Test-Case '-Help exits 0' {
    $r = Invoke-Install @('-Help') -InstallDir (Get-NewDirPath); Assert-True ($r.Code -eq 0 -and $r.Output -match 'FARTEX_INSTALL_DIR') "exit $($r.Code)"
}
Test-Case 'the proxy is honoured (https base, proxy refuses)' {
    if (-not $ProxyUrl) { return }
    $before = Get-ProxyHitCount
    $d = Get-NewDirPath; $r = Invoke-Install ($common + @('-Proxy', $ProxyUrl)) -InstallDir $d -BaseOverride 'https://fartex.invalid/releases'
    Assert-True ($r.Code -eq 3) "exit $($r.Code): $($r.Output)"; Assert-NothingInstalled $d
    if ($before -ge 0) { Assert-True ((Get-ProxyHitCount) -gt $before) 'the proxy was not contacted' }
}
Test-Case 'the process-level temp folders were removed' {
    $now = Get-HostState
    Assert-True ($now.Temp -eq $stateBefore.Temp) "temp folders left: $($now.Temp)"
}

# The function-level tests run in the same engine.
$libArgs = @('-Base', $Base, '-Script', $Script, '-ProxyHitsFile', (Join-Path $work 'none'))
if ($ProxyUrl) { $libArgs += @('-ProxyUrl', $ProxyUrl) }
Write-Output '--- library tests'
& $engine -NoProfile @(if ($ProcessBypass) { '-ExecutionPolicy'; 'Bypass' }) -File (Join-Path $PSScriptRoot 'lib.tests.ps1') @libArgs
if ($LASTEXITCODE -ne 0) { $failed++ }

$env:PATH = $originalPath
Remove-Item -LiteralPath $work -Recurse -Force
$stateAfter = Get-HostState
foreach ($p in 'UserPath', 'RegPath', 'Policy', 'Programs', 'Temp') {
    $ran++
    if ("$($stateBefore.$p)" -ceq "$($stateAfter.$p)") { Write-Output "PASS host unchanged: $p" }
    else { $failed++; Write-Output "FAIL host changed: $p" }
}
Write-Output "SUMMARY ran=$ran failed=$failed"
exit ([int]($failed -gt 0))
