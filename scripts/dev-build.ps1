[CmdletBinding()]
param(
    [ValidateSet('install', 'test', 'frontend', 'all')]
    [string]$Task = 'test',
    [string]$GoBin = 'go',
    [string]$BunBin = 'bun',
    [string]$PythonBin = 'python',
    [string]$CacheRoot = (Join-Path $env:LOCALAPPDATA 'new-api/cache'),
    [string]$BuildTemp = '',
    [ValidateRange(1, 64)][int]$GoMaxProcs = 4,
    [ValidateRange(1, 64)][int]$GoBuildJobs = 2,
    [ValidateRange(1, 64)][int]$GoTestParallel = 2
)

$ErrorActionPreference = 'Stop'
$repoRoot = (Resolve-Path (Join-Path $PSScriptRoot '..')).Path
$CacheRoot = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($CacheRoot)
if (-not $BuildTemp) {
    $BuildTemp = Join-Path $CacheRoot 'tmp'
}
$BuildTemp = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($BuildTemp)
$tools = @{}
if ($Task -in @('test', 'all')) {
    $tools.GoBin = $GoBin
    $tools.PythonBin = $PythonBin
}
if ($Task -in @('install', 'frontend', 'all')) {
    $tools.BunBin = $BunBin
}
foreach ($name in @($tools.Keys)) {
    $tools[$name] = (Get-Command -Name $tools[$name] -CommandType Application -ErrorAction Stop).Source
}

function Invoke-Checked {
    param(
        [Parameter(Mandatory)][string]$Executable,
        [Parameter(Mandatory)][string[]]$Arguments,
        [Parameter(Mandatory)][string]$WorkingDirectory
    )

    Push-Location -LiteralPath $WorkingDirectory
    try {
        & $Executable @Arguments
        if ($LASTEXITCODE -ne 0) {
            throw "Command failed with exit code $LASTEXITCODE`: $Executable $($Arguments -join ' ')"
        }
    }
    finally {
        Pop-Location
    }
}

function Invoke-GoTests {
    param([switch]$IncludeMain)
    Invoke-Checked -Executable $tools.PythonBin -WorkingDirectory $repoRoot -Arguments @(
        '-B', 'scripts/test_go_test_packages.py'
    )
    $arguments = @(
        '-B', 'scripts/go-test-packages.py', 'run', '--module', 'all',
        '--go', $tools.GoBin, '--parallel', "$GoBuildJobs", '--test-parallel', "$GoTestParallel"
    )
    if ($IncludeMain) {
        $arguments += '--include-main'
    }
    $arguments += @('--', '-count=1')
    Invoke-Checked -Executable $tools.PythonBin -WorkingDirectory $repoRoot -Arguments $arguments
}

function Invoke-Frontend {
    $version = Get-Content -LiteralPath (Join-Path $repoRoot 'VERSION') -Raw
    if ([string]::IsNullOrWhiteSpace($version)) {
        $revision = & git -C $repoRoot rev-parse --short=12 HEAD
        if ($LASTEXITCODE -ne 0) {
            throw 'An empty VERSION requires a Git revision for the local build identity'
        }
        $version = "dev-$revision-local"
    }
    $env:VITE_REACT_APP_VERSION = $version.Trim()
    Invoke-Checked -Executable $tools.BunBin -WorkingDirectory (Join-Path $repoRoot 'web') -Arguments @('install', '--frozen-lockfile')
    Invoke-Checked -Executable $tools.BunBin -WorkingDirectory (Join-Path $repoRoot 'web/default') -Arguments @('run', 'typecheck')
    Invoke-Checked -Executable $tools.BunBin -WorkingDirectory (Join-Path $repoRoot 'web/default') -Arguments @('run', 'test')
    Invoke-Checked -Executable $tools.BunBin -WorkingDirectory (Join-Path $repoRoot 'web/default') -Arguments @('run', 'build')
    Invoke-Checked -Executable $tools.BunBin -WorkingDirectory (Join-Path $repoRoot 'web/classic') -Arguments @('run', 'test')
    Invoke-Checked -Executable $tools.BunBin -WorkingDirectory (Join-Path $repoRoot 'web/classic') -Arguments @('run', 'build')

    $embedRoot = Join-Path $repoRoot 'web/dist'
    if (Test-Path -LiteralPath $embedRoot) {
        $existing = Get-Item -LiteralPath $embedRoot -Force
        if (-not $existing.PSIsContainer -or ($existing.Attributes -band [IO.FileAttributes]::ReparsePoint)) {
            throw "Embedded output must be a regular directory: $embedRoot"
        }
    }
    else {
        New-Item -ItemType Directory -Path $embedRoot | Out-Null
    }
    # Refresh the generated entry point while retaining previous hashed assets.
    # This is a development build, not the clean-dist production release path.
    Copy-Item -Path (Join-Path $repoRoot 'web/default/dist/*') -Destination $embedRoot -Recurse -Force
}

$environment = @{
    GOCACHE = (Join-Path $CacheRoot 'go-build')
    GOMODCACHE = (Join-Path $CacheRoot 'go-mod')
    BUN_INSTALL_CACHE_DIR = (Join-Path $CacheRoot 'bun')
    GOMAXPROCS = "$GoMaxProcs"
    GOTMPDIR = (Join-Path $BuildTemp 'go-tmp')
    TEMP = $BuildTemp
    TMP = $BuildTemp
    TMPDIR = $BuildTemp
    VITE_REACT_APP_VERSION = $env:VITE_REACT_APP_VERSION
    PATH = $env:PATH
}
if ($tools.ContainsKey('BunBin')) {
    $environment.PATH = (Split-Path -Parent $tools.BunBin) + [IO.Path]::PathSeparator + $env:PATH
}
$previous = @{}
try {
    foreach ($name in $environment.Keys) {
        $previous[$name] = [Environment]::GetEnvironmentVariable($name, 'Process')
        [Environment]::SetEnvironmentVariable($name, $environment[$name], 'Process')
    }
    foreach ($path in @($env:GOCACHE, $env:GOMODCACHE, $env:BUN_INSTALL_CACHE_DIR, $BuildTemp, $env:GOTMPDIR)) {
        if (-not (Test-Path -LiteralPath $path)) {
            New-Item -ItemType Directory -Path $path -Force | Out-Null
        }
    }
    switch ($Task) {
        'install' {
            Invoke-Checked -Executable $tools.BunBin -WorkingDirectory (Join-Path $repoRoot 'web') -Arguments @('install', '--frozen-lockfile')
        }
        'test' { Invoke-GoTests }
        'frontend' { Invoke-Frontend }
        'all' {
            Invoke-Frontend
            Invoke-GoTests -IncludeMain
        }
    }
}
finally {
    foreach ($name in $previous.Keys) {
        if ($null -eq $previous[$name]) {
            Remove-Item -LiteralPath ('Env:' + $name) -ErrorAction SilentlyContinue
        }
        else {
            [Environment]::SetEnvironmentVariable($name, $previous[$name], 'Process')
        }
    }
}
