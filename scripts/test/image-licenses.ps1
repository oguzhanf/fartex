# Build and verify the shipped Go runtime images without starting the services.
Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'
$PSNativeCommandUseErrorActionPreference = $false

function Invoke-Docker {
    & docker @args
    if ($LASTEXITCODE -ne 0) {
        throw "docker $($args[0]) exited with code $LASTEXITCODE"
    }
}

function Assert-LicenceFile([string]$Directory, [string]$RelativePath) {
    $file = Get-Item -LiteralPath (Join-Path $Directory $RelativePath) -ErrorAction SilentlyContinue
    if ($null -eq $file -or $file.PSIsContainer -or $file.Length -eq 0) {
        throw "Missing or empty licence file /licenses/$RelativePath"
    }
}

$bundledLicences = @{
    api = @('portal/react/LICENSE')
    collector = @(
        'velociraptor-LICENSE-AGPL-3.0.txt'
        'triage/LICENSE-KapeFiles.txt'
        'triage/LICENSE-velociraptor-triage-collector.txt'
    )
    detect = @(
        'chainsaw/LICENCE'
        'sigma/SIGMA-LICENSE'
        'sigma/LICENSE.Detection.Rules.md'
    )
}

$repo = (Resolve-Path -LiteralPath (Join-Path $PSScriptRoot '../..')).Path
$prefix = 'fxhk-licenses-' + [Guid]::NewGuid().ToString('N').Substring(0, 12)
$work = Join-Path $repo "dist/$prefix"
$toolContainer = "$prefix-go"
$toolImage = "${toolContainer}:test"
$images = @()
$containers = @()
$failures = @()

Push-Location -LiteralPath $repo
try {
    [void][IO.Directory]::CreateDirectory($work)

    # Reuse the existing stage with the repository's pinned Go toolchain.
    Invoke-Docker build --quiet --file build/agents.Dockerfile --target testsrc --tag $toolImage . | Out-Null
    $images += $toolImage
    Invoke-Docker create --pull never --network none --name $toolContainer $toolImage sleep infinity | Out-Null
    $containers += $toolContainer
    Invoke-Docker start $toolContainer | Out-Null

    foreach ($service in @('api', 'collector', 'detect', 'gateway', 'agents')) {
        try {
            $container = "$prefix-$service"
            $image = "${container}:test"
            Invoke-Docker build --quiet --file "build/$service.Dockerfile" --target runtime --tag $image . | Out-Null
            $images += $image
            Invoke-Docker create --pull never --network none --name $container $image | Out-Null
            $containers += $container

            $imageDirectory = Join-Path $work $service
            [void][IO.Directory]::CreateDirectory($imageDirectory)
            Invoke-Docker cp "${container}:/licenses" $imageDirectory
            $licences = Join-Path $imageDirectory 'licenses'
            foreach ($file in (@('LICENSE', 'NOTICE', 'go/LICENSE') + $bundledLicences[$service])) {
                if ($null -ne $file) { Assert-LicenceFile $licences $file }
            }

            $binary = "fartex-$service"
            $localBinary = Join-Path $imageDirectory $binary
            Invoke-Docker cp "${container}:/app/$binary" $localBinary
            Invoke-Docker cp $localBinary "${toolContainer}:/tmp/$binary"
            $buildInfo = @(Invoke-Docker exec $toolContainer go version -m "/tmp/$binary")
            if (-not ($buildInfo -match '^\s+path\s+github\.com/oguzhanf/fartex/cmd/')) {
                throw "No fartex Go build information found in $binary"
            }

            $moduleCount = 0
            foreach ($line in $buildInfo) {
                if ($line -match '^\s+dep\s+(\S+)\s+') {
                    $module = $Matches[1]
                    $slug = $module.Replace('/', '_')
                    Assert-LicenceFile $licences "go-licenses/$slug.LICENSE.txt"
                    $moduleCount++
                }
            }
            Write-Output "PASS $service ($moduleCount linked Go modules)"
        } catch {
            $failures += $service
            Write-Output "FAIL $service ($($_.Exception.Message))"
        }
    }
} finally {
    foreach ($container in $containers) {
        try {
            Invoke-Docker rm --force $container | Out-Null
            Write-Output "Removed container $container"
        } catch {
            $failures += "cleanup $container"
            Write-Output "FAIL cleanup $container ($($_.Exception.Message))"
        }
    }
    foreach ($image in $images) {
        try {
            Invoke-Docker image rm --no-prune $image | Out-Null
            Write-Output "Removed image $image"
        } catch {
            $failures += "cleanup $image"
            Write-Output "FAIL cleanup $image ($($_.Exception.Message))"
        }
    }
    if (Test-Path -LiteralPath $work -PathType Container) {
        $resolvedWork = (Resolve-Path -LiteralPath $work).Path
        if ($resolvedWork -eq $work -and (Split-Path -Leaf $resolvedWork) -eq $prefix) {
            Remove-Item -LiteralPath $resolvedWork -Recurse -Force
        }
    }
    Pop-Location
}

if ($failures.Count -ne 0) {
    throw "Image licence checks failed for $($failures -join ', ')"
}
