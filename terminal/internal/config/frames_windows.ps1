$ErrorActionPreference = "Stop"
Add-Type -AssemblyName System.Runtime.WindowsRuntime
$taskMethod = [System.WindowsRuntimeSystemExtensions].GetMethods() | Where-Object {
    $_.Name -eq 'AsTask' -and $_.GetParameters().Length -eq 1 -and
    $_.GetParameters()[0].ParameterType.Name -eq ('IAsyncOperation' + [char]96 + '1')
} | Select-Object -First 1
function Invoke-MediaOperation($operation, [Type]$type) {
    $task = $taskMethod.MakeGenericMethod($type).Invoke($null,@($operation))
    return $task.GetAwaiter().GetResult()
}
$fileType = [Windows.Storage.StorageFile,Windows.Storage,ContentType=WindowsRuntime]
$clipType = [Windows.Media.Editing.MediaClip,Windows.Media.Editing,ContentType=WindowsRuntime]
$file = Invoke-MediaOperation ($fileType::GetFileFromPathAsync($env:AG_VIDEO)) $fileType
$clip = Invoke-MediaOperation ($clipType::CreateFromFileAsync($file)) $clipType
$properties = $clip.GetVideoEncodingProperties()
if (!$properties.Width -or !$properties.Height -or $clip.OriginalDuration.Ticks -le 0) {
    throw "No video stream"
}
