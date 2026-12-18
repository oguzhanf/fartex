# Tests for the functions in install.ps1 (dot-sourced; the main flow does not run).
# Runs unchanged under Windows PowerShell 5.1 and PowerShell 7, on Windows or Linux.
# Environment: FX_BASE (fake release server), FX_SCRIPT (path of install.ps1).
[Diagnostics.CodeAnalysis.SuppressMessageAttribute('PSReviewUnusedParameter', '', Justification = 'Used inside nested functions and script blocks.')]
param(
    [string]$Base = $(if ($env:FX_BASE) { $env:FX_BASE } else { 'http://127.0.0.1:8080' }),
    [string]$Script = $(if ($env:FX_SCRIPT) { $env:FX_SCRIPT } else { '/scripts/install.ps1' }),
    [string]$ProxyHitsFile = $(if ($env:FX_PROXY_HITS) { $env:FX_PROXY_HITS } else { '/state/proxy-hits' }),
    [string]$ProxyUrl = $(if ($env:FX_PROXY_URL) { $env:FX_PROXY_URL } else { 'http://127.0.0.1:8081' })
)
Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'
$script:failed = 0
$script:ran = 0
$work = Join-Path ([IO.Path]::GetTempPath()) ('fxinst-ps-' + [Guid]::NewGuid().ToString('N'))
[void][IO.Directory]::CreateDirectory($work)

. $Script   # test hook: loads the functions only

function Test-Case([string]$Name, [scriptblock]$Body) {
    $script:ran++
    try { & $Body; Write-Output "PASS $Name" }
    catch { $script:failed++; Write-Output "FAIL $Name : $($_.Exception.Message)" }
}
function Assert-True($Condition, [string]$Message) { if (-not $Condition) { throw $Message } }
function Assert-Failure([scriptblock]$Body, [string]$Message) {
    $threw = $false
    try { & $Body } catch { $threw = $true }
    if (-not $threw) { throw $Message }
}
function Get-HitCount { if (Test-Path -LiteralPath $ProxyHitsFile) { @(Get-Content -LiteralPath $ProxyHitsFile).Count } else { -1 } }

Write-Output "PowerShell $($PSVersionTable.PSVersion) on $([Environment]::OSVersion.Platform)"

Test-Case 'bootstrap requires the pinned key and exposes no unsigned mode' {
    Assert-True ($publicKey -ceq 'RWT9mKORqrZNYsOGjSOubXX4cBr2Rq9PZKy30YjZ4/Mxid4EiJYfMX+L') 'wrong public key'
    Assert-True (-not (Get-Command -Name $Script).Parameters.ContainsKey('AllowUnsigned')) 'unsigned override present'
}

Test-Case 'temporary directory creation supplies the ACL atomically' {
    # Linux skips the Windows setup in installer-trust.sh. Check both .NET
    # creation paths here, since checking the resulting ACL misses a late fixup.
    $source = [IO.File]::ReadAllText($Script)
    Assert-True ($source -notmatch 'Set-Acl\s|CreateDirectory\(\s*\$temporaryDirectory\s*\)') 'unprotected creation or late ACL change'
    Assert-True ($source -match 'SetAccessRuleProtection\(\s*\$true,\s*\$false\)') 'inherited rules still enabled'
    Assert-True ($source -match 'Create(?:Directory)?\([^)]*\$acl\s*\)') 'creation lacks a security descriptor'
}

Test-Case 'Get-ReleaseUri accepts https and loopback http' {
    foreach ($u in 'https://github.com/oguzhanf/fartex/releases', 'http://127.0.0.1:8080/x', 'http://127.0.0.1/x', 'http://localhost:9/x', 'http://localhost') {
        [void](Get-ReleaseUri $u)
    }
}
Test-Case 'Get-ReleaseUri refuses everything else' {
    foreach ($u in 'http://example.com/x', 'http://127.0.0.1.evil.example/x', 'http://127.0.0.1@evil.example/x',
        'http://localhost:80x/x', 'ftp://127.0.0.1/x', 'file:///etc/passwd', 'https://user:pw@example.com/x',
        'https:\\example.com\x', 'foo', '', 'http://[::1]/x') {
        Assert-Failure { [void](Get-ReleaseUri $u) } "accepted: '$u'"
    }
}

$sums = @{
    ok        = "$('a' * 64)  fartex-windows-amd64.exe"
    upper     = "$('A' * 64)  fartex-windows-amd64.exe"
    star      = "$('b' * 64) *fartex-windows-amd64.exe"
    one       = "$('c' * 64) fartex-windows-amd64.exe"
    other     = "$('a' * 64)  fartex-linux-amd64`n$('d' * 64)  fartex-windows-amd64.exe"
}
$bad = @{
    tab       = "$('c' * 64)`tfartex-windows-amd64.exe"
    spaces    = "$('c' * 64)   fartex-windows-amd64.exe"
    starspace = "$('c' * 64)  *fartex-windows-amd64.exe"
    mixed     = "$($sums.ok)`n$($sums.ok) extra"
    tabdup    = "$($sums.ok)`n$('a' * 64)`tfartex-windows-amd64.exe"
    dup       = "$('a' * 64)  fartex-windows-amd64.exe`n$('a' * 64)  fartex-windows-amd64.exe"
    path      = "$('a' * 64)  ./fartex-windows-amd64.exe"
    path2     = "$('a' * 64)  dir\fartex-windows-amd64.exe"
    substr    = "$('a' * 64)  xfartex-windows-amd64.exe"
    suffix    = "$('a' * 64)  fartex-windows-amd64.exe.sig"
    short     = "$('a' * 63)  fartex-windows-amd64.exe"
    long      = "$('a' * 65)  fartex-windows-amd64.exe"
    nothex    = "$('g' * 64)  fartex-windows-amd64.exe"
    trailing  = "$('a' * 64)  fartex-windows-amd64.exe extra"
    nospace   = "$('a' * 64)fartex-windows-amd64.exe"
    wrongcase = "$('a' * 64)  FARTEX-WINDOWS-AMD64.EXE"
    leading   = "x $('a' * 64)  fartex-windows-amd64.exe"
    empty     = ''
}
Test-Case 'Get-ExpectedChecksum accepts valid manifest lines' {
    foreach ($k in $sums.Keys) {
        $r = Get-ExpectedChecksum -Manifest $sums[$k] -AssetName 'fartex-windows-amd64.exe'
        Assert-True ($r -match '^[0-9a-fA-F]{64}$') "form '$k' gave '$r'"
    }
    $r = Get-ExpectedChecksum -Manifest $sums.other -AssetName 'fartex-windows-amd64.exe'
    Assert-True ($r -ceq ('d' * 64)) 'picked the wrong line'
}
Test-Case 'Get-ExpectedChecksum accepts CRLF' {
    Assert-True ((Get-ExpectedChecksum -Manifest "$($sums.ok)`r`n" -AssetName 'fartex-windows-amd64.exe') -ceq ('a' * 64)) 'CRLF not accepted'
}
Test-Case 'Get-ExpectedChecksum refuses crafted manifests' {
    foreach ($k in $bad.Keys) {
        $r = Get-ExpectedChecksum -Manifest $bad[$k] -AssetName 'fartex-windows-amd64.exe'
        Assert-True ($null -eq $r) "form '$k' accepted: '$r'"
    }
}

$asset = 'fartex-windows-amd64.exe'
function Save-Test([string]$Path, [long]$MaxBytes = 1048576) {
    $Name = 'out'
    $dest = Join-Path $work ($Name + [Guid]::NewGuid().ToString('N'))
    Save-ReleaseAsset -Uri (Get-ReleaseUri "$Base/$Path") -Destination $dest -DownloadProxy $null -MaxBytes $MaxBytes
    $dest
}
Test-Case 'Save-ReleaseAsset downloads a file' {
    $f = Save-Test "good/latest/download/$asset"
    Assert-True ((Get-Content -LiteralPath $f -Raw) -match 'fake-launcher release=latest') 'wrong content'
}
Test-Case 'Save-ReleaseAsset enforces inclusive byte limits on all three downloads' {
    foreach ($file in 'SHA256SUMS', 'SHA256SUMS.minisig', $asset) {
        $path = "good/latest/download/$file"
        $length = (Get-Item -LiteralPath (Save-Test $path)).Length
        [void](Save-Test $path -MaxBytes $length)
        Assert-Failure { [void](Save-Test $path -MaxBytes ($length - 1)) } "accepted oversized $file"
    }
}
Test-Case 'Save-ReleaseAsset refuses a missing file (404)' { Assert-Failure { [void](Save-Test "good/download/v9.9.9/$asset") } '404 accepted' }
Test-Case 'Save-ReleaseAsset refuses an empty file' { Assert-Failure { [void](Save-Test "empty/latest/download/$asset") } 'empty file accepted' }
Test-Case 'Save-ReleaseAsset follows a relative redirect on loopback' {
    $f = Save-Test "redirrel/latest/download/$asset"
    Assert-True ((Get-Item -LiteralPath $f).Length -gt 0) 'nothing downloaded'
}
Test-Case 'Save-ReleaseAsset refuses a redirect to another http host' { Assert-Failure { [void](Save-Test "redirevil/latest/download/$asset") } 'redirect to http://example.com followed' }
Test-Case 'Save-ReleaseAsset refuses a scheme-relative redirect to another host' { Assert-Failure { [void](Save-Test "redirproto/latest/download/$asset") } 'scheme-relative redirect followed' }
Test-Case 'Save-ReleaseAsset stops a redirect loop' { Assert-Failure { [void](Save-Test "redirloop/latest/download/$asset") } 'loop not stopped' }
Test-Case 'Save-ReleaseAsset uses the given proxy for https' {
    $before = Get-HitCount
    $proxy = [System.Net.WebProxy]::new($ProxyUrl)
    $dest = Join-Path $work 'proxied'
    Assert-Failure { Save-ReleaseAsset -Uri (Get-ReleaseUri 'https://fartex.invalid/x') -Destination $dest -DownloadProxy $proxy -MaxBytes 1024 } 'download did not fail'
    if ($before -ge 0) { Assert-True ((Get-HitCount) -gt $before) 'the proxy was not contacted' }
}

if ($PSVersionTable.PSVersion.Major -ge 6 -and $IsLinux) {
    Test-Case 'main flow refuses a non-Windows platform with exit code 2' {
        $out = & (Get-Process -Id $PID).Path -NoProfile -File $Script -NoRun -NoPath 2>&1
        Assert-True ($LASTEXITCODE -eq 2) "exit code $LASTEXITCODE"
        Assert-True (($out -join ' ') -match 'requires amd64 Windows') 'message missing'
    }
    Test-Case '-Help exits 0 on any platform' {
        $out = & (Get-Process -Id $PID).Path -NoProfile -File $Script -Help 2>&1
        Assert-True ($LASTEXITCODE -eq 0) "exit code $LASTEXITCODE"
        Assert-True (($out -join ' ') -match 'FARTEX_INSTALL_DIR') 'help lacks env var'
    }
}

Remove-Item -LiteralPath $work -Recurse -Force
Write-Output "SUMMARY ran=$script:ran failed=$script:failed"
exit ([int]($script:failed -gt 0))
