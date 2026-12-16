<#
.SYNOPSIS
    Install the fartex launcher for the current Windows user and optionally run its install command.
.DESCRIPTION
    Supports Windows amd64 with PowerShell 5.1 or 7. Installs to
    %LOCALAPPDATA%\Programs\fartex\fartex.exe. The bootstrap downloads and
    verifies the launcher. -Bundle passes a local bundle to the launcher.
#>
[CmdletBinding()]
param(
    [string]$Version = 'latest',
    [string]$Bundle,
    [switch]$NoRun,
    [string]$Proxy,
    [switch]$Yes,
    [switch]$RequireSignature,
    [switch]$AllowUnsigned,
    [string]$ReleaseBase,
    [switch]$AddToPath,
    [switch]$NoPath,
    [Alias('?')][switch]$Help
)

Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'

# The project must replace this placeholder with its public minisign key.
$publicKey = 'RWQ_REPLACE_WITH_PROJECT_PUBLIC_KEY'
$asset = 'fartex-windows-amd64.exe'
$temporaryDirectory = $null
$stagedLauncher = $null
$proxySettings = $null
$previousSecurityProtocol = $null

# FARTEX_INSTALL_DIR replaces %LOCALAPPDATA%\Programs\fartex. It exists for tests and packaging.

function Write-InstallMessage([string]$Message) {
    Write-Information -MessageData $Message -InformationAction Continue
}

function Read-InstallConsent([string]$Prompt) {
    if (-not [Environment]::UserInteractive -or [Console]::IsInputRedirected) { return $false }
    try { return (Read-Host -Prompt "$Prompt [y/N]") -match '^(y|yes)$' }
    catch [System.Management.Automation.PSInvalidOperationException] { return $false }
}

function Get-ReleaseUri([string]$Address) {
    $uri = $null
    if ($Address.Contains('\') -or -not [Uri]::TryCreate($Address, [UriKind]::Absolute, [ref]$uri) -or $uri.UserInfo) {
        throw 'Invalid release URL.'
    }
    if ($uri.Scheme -ne 'https' -and $Address -notmatch '^http://(?:localhost|127\.0\.0\.1)(?::[0-9]+)?(?:[/?#]|$)') {
        throw 'Release downloads require HTTPS or a local HTTP test server.'
    }
    return $uri
}

function Save-ReleaseAsset([Uri]$Uri, [string]$Destination, [System.Net.IWebProxy]$DownloadProxy) {
    for ($redirect = 0; $redirect -le 10; $redirect++) {
        $request = [System.Net.WebRequest]::CreateHttp($Uri)
        $request.AllowAutoRedirect = $false
        $request.Timeout = 30000
        $request.ReadWriteTimeout = 30000
        if ($DownloadProxy) { $request.Proxy = $DownloadProxy }
        $response = $null
        try {
            $response = $request.GetResponse()
            $status = [int]$response.StatusCode
            if ($status -eq 200) {
                $output = [IO.File]::Open($Destination, [IO.FileMode]::CreateNew)
                try { $response.GetResponseStream().CopyTo($output) }
                finally { $output.Dispose() }
                if ([IO.FileInfo]::new($Destination).Length -eq 0) { throw 'The download is empty.' }
                return
            }
            if ($status -notin 301, 302, 303, 307, 308) { throw 'Unexpected HTTP response.' }
            $location = $response.Headers['Location']
            if (-not $location -or $location.Contains('\')) { throw 'Invalid download redirect.' }
            $previousScheme = $Uri.Scheme
            if ($location -match '^[a-z][a-z0-9+.-]*:') { $Uri = Get-ReleaseUri $location }
            elseif ($location.StartsWith('//')) { $Uri = Get-ReleaseUri ($Uri.Scheme + ':' + $location) }
            else { $Uri = Get-ReleaseUri ([Uri]::new($Uri, $location).AbsoluteUri) }
            if ($previousScheme -eq 'https' -and $Uri.Scheme -ne 'https') { throw 'An HTTPS download cannot redirect to HTTP.' }
        }
        catch [System.Net.WebException] {
            $response = $_.Exception.Response
            throw 'The release server or proxy did not complete the download.'
        }
        finally { if ($response) { $response.Dispose() } }
    }
    throw 'Too many download redirects.'
}

# Returns the 64-digit hex checksum (any case) for one exact asset name, or $null.
# The manifest line must be "<64 hex>  <asset>" (one or more spaces or tabs, optional *).
# A path, a longer name, a duplicate line or trailing text gives $null.
function Get-ExpectedChecksum([string]$ManifestPath, [string]$AssetName) {
    $escapedName = [Regex]::Escape($AssetName)
    $entries = @(Get-Content -LiteralPath $ManifestPath | Where-Object { $_ -cmatch "(?:^|[ \t*])$escapedName[ \t]*$" })
    if ($entries.Count -ne 1 -or $entries[0] -cnotmatch "^(?<hash>[0-9a-fA-F]{64})[ \t]+\*?$escapedName$") { return $null }
    return $Matches['hash']
}

# Test hook: dot-sourcing (". .\install.ps1") loads only the functions above.
if ($MyInvocation.InvocationName -eq '.') { return }

if ($Help) {
    Write-InstallMessage @'
Usage: install.ps1 [-Version <tag>] [-Bundle <file>] [-NoRun] [-Proxy <url>]
                   [-Yes] [-RequireSignature | -AllowUnsigned] [-ReleaseBase <url>]
                   [-AddToPath | -NoPath] [-Help | -?]
The default release is latest. -Proxy overrides HTTPS_PROXY and -ReleaseBase
overrides FARTEX_RELEASE_BASE. -Bundle is passed to fartex install. -Yes
consents to prompts and adds the user PATH entry unless -NoPath is set.
With a release key, install minisign to verify the signature. If minisign
is missing, only -AllowUnsigned permits checksum-only installation.
-Yes never grants this permission. -RequireSignature always takes precedence.
Environment: HTTPS_PROXY, FARTEX_RELEASE_BASE, FARTEX_INSTALL_DIR (absolute
folder that replaces %LOCALAPPDATA%\Programs\fartex; for tests).
'@
    exit 0
}

try {
    $isWindowsPlatform = [Environment]::OSVersion.Platform -eq [PlatformID]::Win32NT
    $nativeArchitecture = $env:PROCESSOR_ARCHITEW6432
    if (-not $nativeArchitecture) { $nativeArchitecture = $env:PROCESSOR_ARCHITECTURE }
    if ($isWindowsPlatform) {
        try {
            # CIM reports the hardware architecture even from an emulated x64 process.
            $processors = @(Get-CimInstance -ClassName Win32_Processor -Property Architecture)
            if ($processors.Architecture -contains 12) { $nativeArchitecture = 'ARM64' }
            elseif ($processors.Architecture -contains 9 -and $nativeArchitecture -ne 'ARM64') { $nativeArchitecture = 'AMD64' }
        }
        catch { Write-Verbose 'Native processor query unavailable. Using the Windows architecture environment.' }
    }
    $psVersion = $PSVersionTable.PSVersion
    if (-not $isWindowsPlatform -or $nativeArchitecture -ne 'AMD64' -or
        ($psVersion.Major -ne 7 -and ($psVersion.Major -ne 5 -or $psVersion.Minor -ne 1))) {
        Write-InstallMessage 'This bootstrap requires amd64 Windows and PowerShell 5.1 or 7. Use a supported Windows PC to run it.'
        exit 2
    }
    if ($AddToPath -and $NoPath) {
        Write-InstallMessage 'The PATH options conflict. Run again with only -AddToPath or -NoPath.'
        exit 1
    }
    if ($Version -cne 'latest' -and $Version -cnotmatch '^v[0-9]+\.[0-9]+\.[0-9]+(?:[-+][0-9A-Za-z.+-]+)?$') {
        Write-InstallMessage 'The release version is invalid. Use latest or a release tag such as v0.1.0.'
        exit 1
    }

    try {
        if (-not $PSBoundParameters.ContainsKey('ReleaseBase')) { $ReleaseBase = $env:FARTEX_RELEASE_BASE }
        if (-not $ReleaseBase) { $ReleaseBase = 'https://github.com/oguzhanf/fartex/releases' }
        $baseUri = Get-ReleaseUri $ReleaseBase
        if ($baseUri.Query -or $baseUri.Fragment) { throw 'A release base must be a URL path.' }
        $releasePath = if ($Version -ceq 'latest') { 'latest/download' } else { 'download/' + [Uri]::EscapeDataString($Version) }
        $downloadRoot = $baseUri.AbsoluteUri.TrimEnd('/') + '/' + $releasePath
        if (-not $PSBoundParameters.ContainsKey('Proxy')) { $Proxy = $env:HTTPS_PROXY }
        if ($Proxy) {
            $proxyUri = [UriBuilder]::new($Proxy)
            $proxyUser = $proxyUri.UserName
            $proxyPassword = $proxyUri.Password
            $proxyUri.UserName = ''
            $proxyUri.Password = ''
            $proxySettings = [System.Net.WebProxy]::new($proxyUri.Uri)
            if ($proxyUser) {
                $proxySettings.Credentials = [System.Net.NetworkCredential]::new(
                    [Uri]::UnescapeDataString($proxyUser), [Uri]::UnescapeDataString($proxyPassword))
            }
        }
        if ($PSVersionTable.PSVersion.Major -eq 5) {
            $previousSecurityProtocol = [System.Net.ServicePointManager]::SecurityProtocol
            [System.Net.ServicePointManager]::SecurityProtocol = $previousSecurityProtocol -bor [System.Net.SecurityProtocolType]::Tls12
        }
        $temporaryDirectory = Join-Path ([IO.Path]::GetTempPath()) ('fartex-' + [Guid]::NewGuid().ToString('N'))
        [void][IO.Directory]::CreateDirectory($temporaryDirectory)
        $acl = [System.Security.AccessControl.DirectorySecurity]::new()
        $acl.SetAccessRuleProtection($true, $false)
        $identity = [System.Security.Principal.WindowsIdentity]::GetCurrent()
        try {
            $rule = [System.Security.AccessControl.FileSystemAccessRule]::new($identity.User, 'FullControl',
                'ContainerInherit, ObjectInherit', 'None', 'Allow')
            $acl.AddAccessRule($rule)
        }
        finally { $identity.Dispose() }
        Set-Acl -LiteralPath $temporaryDirectory -AclObject $acl
        $downloadedLauncher = Join-Path $temporaryDirectory $asset
        $checksums = Join-Path $temporaryDirectory 'SHA256SUMS'
        $signature = Join-Path $temporaryDirectory 'SHA256SUMS.minisig'
        Save-ReleaseAsset -Uri (Get-ReleaseUri "$downloadRoot/$asset") -Destination $downloadedLauncher -DownloadProxy $proxySettings
        Save-ReleaseAsset -Uri (Get-ReleaseUri "$downloadRoot/SHA256SUMS") -Destination $checksums -DownloadProxy $proxySettings
        Save-ReleaseAsset -Uri (Get-ReleaseUri "$downloadRoot/SHA256SUMS.minisig") -Destination $signature -DownloadProxy $proxySettings
        $minisign = $null
        $placeholderKey = $publicKey.StartsWith('RWQ_REPLACE_WITH_', [StringComparison]::Ordinal)
        if (-not $placeholderKey) {
            $minisign = Get-Command -Name minisign -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1
        }
    }
    catch {
        Write-InstallMessage 'Could not download the release assets securely. Installation requires the launcher, checksum manifest and signature file. Check the release URL, connection or proxy and retry.'
        Write-InstallMessage 'For offline use, obtain the Windows launcher, SHA256SUMS and its signature from the same release on a connected machine. Verify the manifest with the project key when available and match the launcher SHA256. Transfer the verified launcher and run fartex-windows-amd64.exe install --bundle <file> on the offline PC.'
        exit 3
    }

    try {
        $verificationFailure = 'SHA256SUMS must contain exactly one valid entry for the Windows launcher.'
        $expected = Get-ExpectedChecksum -ManifestPath $checksums -AssetName $asset
        if (-not $expected) { throw $verificationFailure }
        $verificationFailure = 'The launcher SHA256 could not be matched to SHA256SUMS.'
        if ((Get-FileHash -LiteralPath $downloadedLauncher -Algorithm SHA256).Hash -ne $expected) { throw $verificationFailure }
        if ($placeholderKey) {
            Write-InstallMessage 'WARNING: The project minisign public key is a placeholder. The launcher SHA256 was checked against the unsigned manifest.'
            $verificationFailure = 'The project signing key is unavailable and signature verification is required.'
            if ($RequireSignature) { throw $verificationFailure }
        }
        elseif ($minisign) {
            $verificationFailure = 'Minisign could not authenticate SHA256SUMS with the project signing key.'
            & $minisign.Source -Vm $checksums -x $signature -P $publicKey
            if ($LASTEXITCODE -ne 0) { throw $verificationFailure }
        }
        else {
            Write-InstallMessage 'Minisign is unavailable. The launcher SHA256 matches the downloaded manifest, which still needs signature verification.'
            Write-InstallMessage "Download SHA256SUMS and SHA256SUMS.minisig from the same release into one directory and run: minisign -Vm SHA256SUMS -x SHA256SUMS.minisig -P $publicKey"
            Write-InstallMessage 'Install minisign and rerun with -RequireSignature to verify the manifest in the bootstrap.'
            $verificationFailure = 'Minisign is unavailable and signature verification is required.'
            if ($RequireSignature) { throw $verificationFailure }
            if (-not $AllowUnsigned) {
                Write-InstallMessage 'Install minisign and retry, or explicitly use -AllowUnsigned for checksum verification only.'
                exit 4
            }
            Write-InstallMessage 'WARNING: minisign is unavailable. Skipping signature verification. Only the checksum was checked.'
        }
    }
    catch {
        Write-InstallMessage "$verificationFailure Installation needs verified release assets. Obtain fresh assets from the official release and retry with the project signing key and minisign if required."
        exit 4
    }

    try {
        $installDirectory = if ($env:FARTEX_INSTALL_DIR) { $env:FARTEX_INSTALL_DIR } else { Join-Path $env:LOCALAPPDATA 'Programs\fartex' }
        if (-not [IO.Path]::IsPathRooted($installDirectory)) { throw 'The install folder must be an absolute path.' }
        [void][IO.Directory]::CreateDirectory($installDirectory)
        $installedLauncher = Join-Path $installDirectory 'fartex.exe'
        $stagedLauncher = Join-Path $installDirectory ('.fartex-' + [Guid]::NewGuid().ToString('N') + '.tmp')
        [IO.File]::Copy($downloadedLauncher, $stagedLauncher)
        # Check the staged copy too, so that the file we install is the file we verified.
        if ((Get-FileHash -LiteralPath $stagedLauncher -Algorithm SHA256).Hash -ne $expected) {
            Write-InstallMessage 'The staged launcher changed after verification. Installation stopped. Retry with a trusted Fartex release.'
            exit 4
        }
        if ([IO.File]::Exists($installedLauncher)) {
            [IO.File]::Replace($stagedLauncher, $installedLauncher, [System.Management.Automation.Language.NullString]::Value)
        }
        else { [IO.File]::Move($stagedLauncher, $installedLauncher) }
    }
    catch {
        $nativeError = $_.Exception.GetBaseException().HResult -band 0xffff
        if ($nativeError -in 32, 33) {
            Write-InstallMessage 'The fartex executable is locked. Close running fartex processes and rerun the bootstrap to replace it.'
        }
        else { Write-InstallMessage 'Could not write the installed launcher. Close fartex if it is open and check write access to %LOCALAPPDATA%\Programs\fartex before retrying.' }
        exit 5
    }
    Write-InstallMessage 'Installed fartex in %LOCALAPPDATA%\Programs\fartex.'

    if (-not $NoPath -and ($AddToPath -or $Yes -or (Read-InstallConsent 'Add fartex to your user PATH?'))) {
        try {
            $userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
            $present = ($userPath -split ';' | Where-Object {
                [Environment]::ExpandEnvironmentVariables($_.Trim().Trim('"')).TrimEnd('\') -eq $installDirectory
            })
            if (-not $present) {
                if ($userPath -and -not $userPath.EndsWith(';')) { $userPath += ';' }
                [Environment]::SetEnvironmentVariable('Path', $userPath + $installDirectory, 'User')
                Write-InstallMessage 'Added fartex to your user PATH. Open a new terminal to use it.'
            }
        }
        catch {
            Write-InstallMessage 'The launcher was installed, but the user PATH update failed. Run the bootstrap again with -AddToPath or use the installed executable directly.'
            exit 1
        }
    }

    if (-not $NoRun) {
        $launcherArguments = @('install')
        if ($PSBoundParameters.ContainsKey('Bundle')) { $launcherArguments += @('--bundle', $Bundle) }
        if ($Yes) { $launcherArguments += '--yes' }
        try {
            & $installedLauncher @launcherArguments
            if ($LASTEXITCODE -ne 0) { throw 'Launcher install failed.' }
        }
        catch {
            Write-InstallMessage 'The launcher was installed, but its install command failed. Review its output and retry the install command using %LOCALAPPDATA%\Programs\fartex\fartex.exe.'
            exit 1
        }
    }
    exit 0
}
catch {
    Write-InstallMessage 'The bootstrap stopped unexpectedly. Rerun with -Help to check the options and report the failure if it persists.'
    exit 1
}
finally {
    if ($null -ne $previousSecurityProtocol) { [System.Net.ServicePointManager]::SecurityProtocol = $previousSecurityProtocol }
    try { if ($stagedLauncher) { [IO.File]::Delete($stagedLauncher) } }
    catch { Write-Verbose 'Could not remove the temporary launcher from the installation directory.' }
    try { if ($temporaryDirectory -and [IO.Directory]::Exists($temporaryDirectory)) { [IO.Directory]::Delete($temporaryDirectory, $true) } }
    catch { Write-Verbose 'Could not remove the temporary download directory.' }
}
