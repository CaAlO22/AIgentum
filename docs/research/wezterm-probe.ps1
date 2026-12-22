#requires -Version 7.0
# Run only with a trusted WezTerm binary. This probe never sends data to a model.
param(
    [Parameter(Mandatory)] [string] $WezTermGui,
    [string] $GitBash = 'C:\Program Files\Git\bin\bash.exe',
    [ValidateRange(1, 10)] [int] $Runs = 1
)
$ErrorActionPreference = 'Stop'
$exe = (Resolve-Path -LiteralPath $WezTermGui).Path
$bash = (Resolve-Path -LiteralPath $GitBash).Path
$dir = Join-Path ([IO.Path]::GetTempPath()) ("aigentum-probe-" + [guid]::NewGuid().ToString('N'))
[void](New-Item -ItemType Directory -Path $dir)
Write-Output "Probe files in $dir"
@'
local w = require 'wezterm'
w.on('update-status', function(_, pane)
  local ok, res = pcall(function()
    local data = { screen = pane:get_lines_as_text(200), outputs = {} }
    for _, z in ipairs(pane:get_semantic_zones()) do
      if z.semantic_type == 'Output' then
        local entry = { first = z.start_y, last = z.end_y, raw = pane:get_text_from_semantic_zone(z) }
        -- Diagnostic only. On other versions this can include the following prompt.
        z.end_y = z.end_y + 1
        entry.extended = pane:get_text_from_semantic_zone(z)
        table.insert(data.outputs, entry)
      end
    end
    return w.json_encode(data)
  end)
  local file = assert(io.open(w.config_dir .. '/zones.json', 'w'))
  file:write(ok and res or w.json_encode({error = tostring(res)}))
  file:close()
end)
return {check_for_updates=false, color_scheme='Builtin Solarized Dark', use_ime=true,
        status_update_interval=300, exit_behavior='Close', enable_tab_bar=false}
'@ | Set-Content -LiteralPath "$dir\probe.lua" -Encoding utf8NoBOM

$fixture = @'
printf ready > "$1"
printf '\033]133;A\007$ \033]133;B\007demo test\n'
sleep 0.2
printf '\033]133;C;\007ERROR 测试：？\nsecond-line\nthird-line\n'
sleep 0.2
printf '\033]133;D;1\007\033]133;A\007$ \033]133;B\007'
printf 'second test\n\033]133;C;\007one line 你好：？\n\033]133;D;1\007\033]133;A\007$ \033]133;B\007'
sleep 3
'@
[IO.File]::WriteAllText("$dir\probe.sh", $fixture.Replace([string][char]13, ''))
foreach ($n in 1..$Runs) {
    $runDir = Join-Path $dir "run-$n"
    [void](New-Item -ItemType Directory -Path $runDir)
    Copy-Item -LiteralPath "$dir\probe.lua", "$dir\probe.sh" -Destination $runDir
    $arguments = "--config-file ""$runDir\probe.lua"" start --always-new-process --cwd ""$runDir"" -- ""$bash"" --noprofile --norc ./probe.sh ready"
    $timer = [Diagnostics.Stopwatch]::StartNew()
    $p = Start-Process -FilePath $exe -WorkingDirectory $runDir -ArgumentList $arguments -WindowStyle Hidden -PassThru -RedirectStandardError "$runDir\stderr.txt"
    try {
        while (-not [IO.File]::Exists("$runDir\ready")) {
            if ($p.HasExited -or $timer.ElapsedMilliseconds -gt 10000) { throw "Missing Bash marker, see $runDir\stderr.txt" }
            Start-Sleep -Milliseconds 10
        }
        $elapsed = $timer.ElapsedMilliseconds
        Start-Sleep -Milliseconds 1900
        $p.Refresh()
        $ws = [math]::Round($p.WorkingSet64 / 1MB, 1)
        $priv = [math]::Round($p.PrivateMemorySize64 / 1MB, 1)
        if (-not $p.WaitForExit(8000)) { throw 'Probe did not exit' }
        $result = Get-Content -Raw -Encoding UTF8 -LiteralPath "$runDir\zones.json" | ConvertFrom-Json
        if ($result.error) { throw $result.error }
        if ($result.outputs.Count -ne 2 -or $result.screen -notmatch 'one line 你好：？') { throw 'Missing fixture output' }
        $expected = @("ERROR 测试：？" + [char]10 + "second-line" + [char]10 + "third-line")
        $expected += 'one line 你好：？'
        [pscustomobject]@{
            Run = $n
            ShellReadyMs = $elapsed
            GuiWorkingSetMiB = $ws
            GuiPrivateMiB = $priv
            RawComplete = ($result.outputs[0].raw.TrimEnd() -ceq $expected[0] -and $result.outputs[1].raw.TrimEnd() -ceq $expected[1])
            ExtendedComplete = ($result.outputs[0].extended.TrimEnd() -ceq $expected[0] -and $result.outputs[1].extended.TrimEnd() -ceq $expected[1])
        }
    } finally {
        if (-not $p.HasExited) { $p.Kill() }
        $p.Dispose()
    }
}
