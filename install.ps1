# Install the kern CLI on Windows (amd64 or arm64).
#
#   irm https://raw.githubusercontent.com/Dvorinka/kern/master/install.ps1 | iex
#
# $env:KERN_VERSION      pin a release (default: latest)
# $env:KERN_INSTALL_DIR  target directory (default: %LOCALAPPDATA%\Programs\kern)
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'

$repo = 'Dvorinka/kern'
$dir = if ($env:KERN_INSTALL_DIR) { $env:KERN_INSTALL_DIR } else { Join-Path $env:LOCALAPPDATA 'Programs\kern' }
$arch = switch ($env:PROCESSOR_ARCHITECTURE) {
  'AMD64' { 'amd64' }
  'ARM64' { 'arm64' }
  default { throw "unsupported architecture $env:PROCESSOR_ARCHITECTURE" }
}

$tag = $env:KERN_VERSION
if (-not $tag) {
  $tag = (Invoke-RestMethod "https://api.github.com/repos/$repo/releases/latest").tag_name
}
$base = "https://github.com/$repo/releases/download/$tag"

$tmp = Join-Path ([IO.Path]::GetTempPath()) ("kern-" + [guid]::NewGuid())
New-Item -ItemType Directory -Path $tmp | Out-Null
try {
  $sums = (Invoke-WebRequest -UseBasicParsing "$base/SHA256SUMS").Content
  if ($sums -is [byte[]]) { $sums = [Text.Encoding]::UTF8.GetString($sums) }
  $table = @{}
  foreach ($line in $sums -split "`n") {
    $f = $line.Trim() -split '\s+'
    if ($f.Count -eq 2) { $table[$f[1].TrimStart('*')] = $f[0] }
  }

  # Prefer the CLI-only zip; releases before it ship the full tar.gz bundle.
  $asset = @("kern-cli-$tag-windows-$arch.zip", "kern-$tag-windows-$arch.tar.gz") |
    Where-Object { $table.ContainsKey($_) } | Select-Object -First 1
  if (-not $asset) { throw "release $tag has no archive for windows/$arch" }

  $file = Join-Path $tmp $asset
  Invoke-WebRequest -UseBasicParsing "$base/$asset" -OutFile $file
  $got = (Get-FileHash -Algorithm SHA256 $file).Hash.ToLower()
  if ($got -ne $table[$asset].ToLower()) { throw "checksum mismatch for $asset" }

  if ($asset.EndsWith('.zip')) {
    Expand-Archive -Path $file -DestinationPath $tmp -Force
  } else {
    tar -xzf $file -C $tmp  # bsdtar ships with Windows 10 1803+
    if ($LASTEXITCODE -ne 0) { throw "tar failed extracting $asset" }
  }

  New-Item -ItemType Directory -Force -Path $dir | Out-Null
  $target = Join-Path $dir 'kern.exe'
  # A running kern.exe cannot be overwritten, but it can be renamed aside.
  if (Test-Path $target) { Move-Item -Force $target "$target.old" }
  Copy-Item (Join-Path $tmp 'kern.exe') $target
  Write-Host "kern $tag installed to $target"

  $userPath = "$([Environment]::GetEnvironmentVariable('Path', 'User'))"
  if (($userPath -split ';') -notcontains $dir) {
    [Environment]::SetEnvironmentVariable('Path', ($userPath.TrimEnd(';') + ";$dir"), 'User')
    Write-Host "added $dir to your user PATH; open a new terminal to use kern"
  }
} finally {
  Remove-Item -Recurse -Force $tmp -ErrorAction SilentlyContinue
}
