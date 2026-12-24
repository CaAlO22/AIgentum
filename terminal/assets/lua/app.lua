local wezterm = require 'wezterm'

local function read_file(path)
  if type(path) ~= 'string' or path == '' then
    return nil
  end
  local ok, f = pcall(io.open, path, 'rb')
  if not ok or not f then
    return nil
  end
  local s = f:read(512 * 1024)
  f:close()
  return s
end

local tmp_seq = 0
local function write_file_atomic(path, data)
  tmp_seq = tmp_seq + 1
  local tmp = path .. '.tmp.' .. tostring(tmp_seq)
  local ok, f = pcall(io.open, tmp, 'wb')
  if not ok or not f then
    return false
  end
  f:write(data)
  f:close()
  -- Windows MSVCRT rename does not overwrite; readers without FILE_SHARE_DELETE
  -- can hold the target briefly. Retry with pure-Lua wait (never yield in UI callbacks).
  for attempt = 1, 8 do
    os.remove(path)
    if os.rename(tmp, path) then
      return true
    end
    if attempt < 8 then
      local spin = 0
      while spin < 40000 do spin = spin + 1 end
    end
  end
  local wok, wf = pcall(io.open, path, 'wb')
  if wok and wf then
    wf:write(data)
    wf:close()
    os.remove(tmp)
    return true
  end
  os.remove(tmp)
  return false
end

local function dirname(p)
  return (p:gsub('/[^/]*$', ''))
end

local settings_path = os.getenv('AIGENTUM_INSTANCE_SETTINGS')
local settings = {}
if settings_path then
  local raw = read_file(settings_path)
  if raw then
    local ok, decoded = pcall(wezterm.json_parse, raw)
    if ok and type(decoded) == 'table' then
      settings = decoded
    end
  end
end

local instance_id = tostring(settings.instance_id or 'unknown')
local bridge_dir = tostring(settings.bridge_dir or '')

local function debug_log(msg)
  if not settings.test_harness then return end
  local f = io.open(bridge_dir .. '/../lua_debug.log', 'ab')
  if f then f:write(tostring(msg), '\n') f:close() end
end

local presets = {
  dark = {
    color_scheme = 'Builtin Solarized Dark',
    foreground = '#d8dee9', background = '#000000',
    cursor_bg = '#d8dee9', cursor_fg = '#000000', cursor_border = '#d8dee9',
    selection_bg = '#334455', selection_fg = '#ffffff', accent = '#7dcfff',
  },
  light = {
    color_scheme = 'Builtin Solarized Light',
    foreground = '#2b2b2b', background = '#f2eee8',
    cursor_bg = '#2b2b2b', cursor_fg = '#f2eee8', cursor_border = '#2b2b2b',
    selection_bg = '#c9d6e3', selection_fg = '#111111', accent = '#1f6feb',
  },
}

local function hex6(v)
  return type(v) == 'string' and v:match('^#%x%x%x%x%x%x$') ~= nil
end

local function builtin_schemes()
  local ok, m = pcall(function() return wezterm.color.get_builtin_schemes() end)
  if ok and type(m) == 'table' then
    return m
  end
  return nil
end

local current_accent = presets.dark.accent
local current_scheme_name = 'dark'

local function build_overrides(ap)
  ap = type(ap) == 'table' and ap or {}
  local scheme = tostring(ap.scheme or 'dark')
  local base = presets.dark
  local scheme_name = scheme
  local warn = nil
  if scheme == 'dark' then
    base = presets.dark
  elseif scheme == 'light' then
    base = presets.light
  else
    local all = builtin_schemes()
    if all and all[scheme] ~= nil then
      base = { color_scheme = scheme, accent = presets.dark.accent }
    else
      base = presets.dark
      warn = '主题 ' .. scheme .. ' 不存在，已回退深色预设'
      scheme_name = 'dark'
    end
  end
  local colors = {
    foreground = base.foreground,
    background = base.background,
    cursor_bg = base.cursor_bg,
    cursor_fg = base.cursor_fg,
    cursor_border = base.cursor_border,
    selection_bg = base.selection_bg,
    selection_fg = base.selection_fg,
  }
  local col = type(ap.colors) == 'table' and ap.colors or {}
  if hex6(col.foreground) then colors.foreground = col.foreground end
  if hex6(col.background) then colors.background = col.background end
  if hex6(col.cursor) then
    colors.cursor_bg = col.cursor
    colors.cursor_border = col.cursor
  end
  if hex6(col.selection) then colors.selection_bg = col.selection end
  local accent = base.accent
  if hex6(col.accent) then accent = col.accent end

  local ov = {
    color_scheme = base.color_scheme,
    colors = colors,
  }
  local windows = wezterm.target_triple:find('windows') ~= nil
  local fonts = windows
      and { 'Cascadia Mono', 'Consolas', 'Microsoft YaHei', 'Segoe UI Emoji', 'JetBrains Mono' }
      or { 'JetBrains Mono', 'Noto Sans CJK SC', 'DejaVu Sans', 'Noto Color Emoji' }
  if type(ap.font) == 'string' and ap.font ~= '' then
    table.insert(fonts, 1, ap.font)
  end
  ov.font = wezterm.font_with_fallback(fonts)
  -- Always override the startup image, including when /theme clear removes it.
  ov.background = {}
  local source = ap.background_image
  if type(ap.background_video) == 'string' and ap.background_video ~= '' then
    source = 'ag-video:' .. ap.background_video
  end
  if type(source) == 'string' and source ~= '' then
    local bg = colors.background or ((builtin_schemes() or {})[base.color_scheme] or {}).background
    ov.background = {
      { source = { Color = tostring(bg or '#000000') }, width = '100%', height = '100%' },
      { source = { File = source }, horizontal_align = 'Center',
        vertical_align = 'Middle', opacity = 0.24, repeat_x = 'NoRepeat', repeat_y = 'NoRepeat' },
    }
  end
  if type(ap.font_size) == 'number' and ap.font_size > 0 and ap.font_size <= 200 then
    ov.font_size = ap.font_size
  end
  return ov, accent, scheme_name, warn
end

local initial_ap = settings.appearance
local initial_raw = nil
if type(settings.config_path) == 'string' and settings.config_path ~= '' then
  local raw = read_file(settings.config_path)
  if raw then
    local ok, data = pcall(wezterm.json_parse, raw)
    if ok and type(data) == 'table' and (data.version == nil or data.version == 1)
        and (data.appearance == nil or type(data.appearance) == 'table') then
      initial_raw = raw
      if type(data.appearance) == 'table' then
        initial_ap = data.appearance
      end
    end
  end
end
local initial_ov, initial_accent, initial_scheme_name = build_overrides(initial_ap)
current_accent = initial_accent
current_scheme_name = initial_scheme_name
if bridge_dir ~= '' then
  -- On Lua config reload the live hot-reloaded accent file must not be reset.
  if read_file(bridge_dir .. '/accent') == nil then
    write_file_atomic(bridge_dir .. '/accent', initial_accent)
  end
end

local config = {
  check_for_updates = false,
  automatically_reload_config = true,
  use_ime = true,
  color_scheme = initial_ov.color_scheme,
  colors = initial_ov.colors,
  font = initial_ov.font,
  font_size = initial_ov.font_size or 12,
  enable_tab_bar = true,
  initial_cols = 120,
  initial_rows = 30,
  background = initial_ov.background,
  use_fancy_tab_bar = true,
  show_close_tab_button_in_tabs = true,
  window_decorations = 'INTEGRATED_BUTTONS|RESIZE',
  integrated_title_button_alignment = 'Right',
  integrated_title_button_style = 'Windows',
  integrated_title_buttons = { 'Hide', 'Maximize', 'Close' },
  hide_tab_bar_if_only_one_tab = false,
  window_padding = { left = 6, right = 6, top = 4, bottom = 4 },
  scrollback_lines = 10000,
  enable_scroll_bar = false,
  exit_behavior = 'Close',
  window_close_confirmation = 'NeverPrompt',
  status_update_interval = 1000,
  default_workspace = 'aigentum-' .. instance_id,
  default_cwd = settings.cwd,
  default_prog = settings.default_prog,
  set_environment_variables = settings.env or {},
}

-- Keep per-monitor DPI scaling. Use subpixel glyphs on Windows RGB LCDs.
if wezterm.target_triple:find('windows') then
  config.freetype_load_target = 'HorizontalLcd'
  config.freetype_render_target = 'HorizontalLcd'
  config.win32_system_backdrop = 'Disable'
  -- Use a hardware, FIFO-presented swap chain during window moves. Leave
  -- software-only machines and non-GUI config readers on the GL default.
  if wezterm.gui and os.getenv('AIGENTUM_RENDERER') ~= 'OpenGL' then
    local ok, adapters = pcall(wezterm.gui.enumerate_gpus)
    if ok then
      for _, gpu in ipairs(adapters) do
        if (gpu.backend == 'Dx12' or gpu.backend == 'Vulkan')
            and (gpu.device_type == 'IntegratedGpu' or gpu.device_type == 'DiscreteGpu') then
          config.front_end = 'WebGpu'
          config.webgpu_preferred_adapter = gpu
          config.max_fps = 120
          if gpu.backend == 'Dx12' then break end
        end
      end
    end
  end
end

local function decode_var(value)
  if type(value) ~= 'string' then
    return ''
  end
  return value
end

local function b64decode_padded(s)
  local pad = (4 - (#s % 4)) % 4
  local ok, out = pcall(function()
    return wezterm.base64_decode(s .. string.rep('=', pad))
  end)
  if ok and type(out) == 'string' then
    return out
  end
  return nil
end

local function decode_token(value, pattern, minLen, maxLen)
  if type(value) ~= 'string' then
    return nil
  end
  local function ok_len(s)
    return type(s) == 'string' and s:match(pattern) ~= nil
      and (#s >= minLen) and (#s <= maxLen)
  end
  if ok_len(value) then
    return value
  end
  local d = b64decode_padded(value)
  if ok_len(d) then
    return d
  end
  return nil
end

local pane_states = {}

local function state_for(pane)
  local pid = pane:pane_id()
  local st = pane_states[pid]
  if not st then
    st = { session_id = '', done_seq = 0 }
    pane_states[pid] = st
  end
  return st
end

local function trim_trailing(s)
  return (s:gsub('[ \t\r\n]+$', ''))
end

local function first_line(s)
  return (s:gsub('\r', ''):match('^([^\n]*)') or ''):gsub('%s+$', '')
end

local function zone_copy(z)
  return {
    semantic_type = z.semantic_type,
    start_x = z.start_x,
    start_y = z.start_y,
    end_x = z.end_x,
    end_y = z.end_y,
  }
end

local function zone_text(pane, z)
  local ok, t = pcall(function() return pane:get_text_from_semantic_zone(z) end)
  if ok and type(t) == 'string' then
    return t:gsub('\r\n', '\n'):gsub('\r', '\n')
  end
  return nil
end

local function region_text(pane, sx, sy, ex, ey)
  local ok, t = pcall(function() return pane:get_text_from_region(sx, sy, ex, ey) end)
  if ok and type(t) == 'string' then
    return t:gsub('\r\n', '\n'):gsub('\r', '\n')
  end
  return nil
end

local function is_real_output_zone(zz)
  if type(zz) ~= 'table' or zz.semantic_type ~= 'Output' then
    return false
  end
  local sx, ex = tonumber(zz.start_x) or 0, tonumber(zz.end_x) or 0
  local sy, ey = tonumber(zz.start_y) or 0, tonumber(zz.end_y) or 0
  return not (sy == ey and ex <= sx)
end

local function last_cmd_input_index(zones)
  for i = #zones, 1, -1 do
    local zz = zones[i]
    if zz.semantic_type == 'Input' then
      local sx, ex = tonumber(zz.start_x) or 0, tonumber(zz.end_x) or 0
      local sy, ey = tonumber(zz.start_y) or 0, tonumber(zz.end_y) or 0
      if ex > sx or ey > sy then
        return i
      end
    end
  end
  return 0
end

-- Extracts a completed command's Output zone without dropping the last line (#5346)
-- and without pulling in the next prompt (which may still be an open zone).
local function extract_output(pane, forced_zidx, force_partial)
  local okz, zones = pcall(function() return pane:get_semantic_zones() end)
  if not okz or type(zones) ~= 'table' or #zones == 0 then
    return '', 'unavailable'
  end
  local z = nil
  local zidx = 0
  if type(forced_zidx) == 'number' and forced_zidx >= 1 and forced_zidx <= #zones and is_real_output_zone(zones[forced_zidx]) then
    z = zones[forced_zidx]
    zidx = forced_zidx
  else
    for i = #zones, 1, -1 do
      if is_real_output_zone(zones[i]) then
        z = zones[i]
        zidx = i
        break
      end
    end
  end
  if not z then
    return '', 'unavailable'
  end
  local lastIn = last_cmd_input_index(zones)
  if type(forced_zidx) ~= 'number' and lastIn > zidx then
    return '', 'complete'
  end

  local cols = 200
  local okd, dims = pcall(function() return pane:get_dimensions() end)
  if okd and type(dims) == 'table' and dims.cols then
    cols = dims.cols
  end

  local next_prompt = nil
  for j = zidx + 1, #zones do
    if zones[j].semantic_type ~= 'Output' and zones[j].start_y >= z.end_y then
      next_prompt = zones[j]
      break
    end
  end
  local same_row = next_prompt ~= nil and next_prompt.start_y == z.end_y
  local prompt_line = ''
  if next_prompt then
    prompt_line = first_line(zone_text(pane, next_prompt) or '')
  end

  local function strip_prompt_tail(s)
    if not s then return nil end
    s = trim_trailing(s)
    if same_row and next_prompt then
      local lines = {}
      for line in (s .. '\n'):gmatch('([^\n]*)\n') do
        table.insert(lines, line)
      end
      if #lines > 0 then
        local last = lines[#lines]
        if prompt_line ~= '' then
          local ppos = last:find(prompt_line, 1, true)
          if ppos then last = last:sub(1, ppos - 1) end
        elseif next_prompt.start_x and next_prompt.start_x >= 0 then
          last = last:sub(1, next_prompt.start_x)
        end
        lines[#lines] = trim_trailing(last)
      end
      return trim_trailing(table.concat(lines, '\n'))
    end
    return trim_trailing(s)
  end

  -- Bundled patched carrier exposes exact StableRowIndex rows with wrap-aware joining
  -- (avoids both #5346 last-row loss and get_text_from_region column/row trimming ambiguity).
  local exact = nil
  if type(pane.get_rows_text_exact) == 'function' then
    local oke, te = pcall(function()
      return pane:get_rows_text_exact(tonumber(z.start_y) or 0, tonumber(z.end_y) or 0)
    end)
    if oke and type(te) == 'string' then
      exact = te:gsub('\r\n', '\n'):gsub('\r', '\n')
    end
  end
  local rect = region_text(pane, 0, z.start_y, cols, z.end_y + 1)
  local raw = zone_text(pane, z)
  local out = exact ~= nil and strip_prompt_tail(exact)
    or (rect ~= nil and strip_prompt_tail(rect) or nil)
  local raw_clean = raw and trim_trailing(raw) or nil
  if (out == nil or out == '') and raw_clean ~= nil and raw_clean ~= '' then
    out = raw_clean
  end
  debug_log('extract z=' .. tostring(z.start_y) .. '-' .. tostring(z.end_y) .. ' out=' .. tostring(out and #out or -1) .. ' same_row=' .. tostring(same_row))
  if out == nil then
    return '', 'unavailable'
  end
  local cap = 'complete'
  local truncated = false
  if #out > 262144 then
    out = out:sub(1, 262144)
    truncated = true
  end
  if force_partial and cap == 'complete' then
    cap = 'partial'
  end
  return out, truncated and 'partial' or cap
end

-- Snapshot at command completion (after OSC 133;D and next prompt), before the helper UI redraws.
-- Commands with no new Output zone (e.g. `true`) get empty complete output instead of an older zone.
local function snapshot_command_output(pane, seq, attempt)
  attempt = tonumber(attempt) or 1
  local st = state_for(pane)
  local sid = st.session_id
  st.snaps = st.snaps or {}
  if st.snaps[seq] then
    return
  end
  local okz, zones = pcall(function() return pane:get_semantic_zones() end)
  local lzi = 0
  if okz and type(zones) == 'table' then
    for i = #zones, 1, -1 do
      if is_real_output_zone(zones[i]) then
        lzi = i
        break
      end
    end
  end
  local lastIn = (okz and type(zones) == 'table') and last_cmd_input_index(zones) or 0

  local function retry_later()
    wezterm.time.call_after(0.05, function()
      local okr, errr = pcall(snapshot_command_output, pane, seq, attempt + 1)
      if not okr then
        debug_log('snapshot retry error: ' .. tostring(errr))
      end
    end)
  end

  if not okz or type(zones) ~= 'table' then
    if attempt < 12 then
      retry_later()
      return
    end
  elseif lzi == 0 and attempt < 4 then
    retry_later()
    return
  end

  local out, cap = '', 'complete'
  if lzi > 0 and not (lastIn > lzi or (lastIn > 0 and zones[lzi].start_y < zones[lastIn].end_y)) then
    out, cap = extract_output(pane, lzi, false)
    if cap == 'unavailable' and attempt < 12 then
      retry_later()
      return
    end
  end
  if st.session_id ~= sid or st.done_seq ~= seq then
    return
  end
  st.snaps[seq] = { session_id = sid, output = out, capture = cap }
  debug_log('snap store ' .. wezterm.json_encode({ seq = seq, attempt = attempt, cap = cap, sid = sid, cur_sess = st.session_id, cur_seq = st.done_seq, out = out, lzi = lzi, li = lastIn }))
  for k, _ in pairs(st.snaps) do
    if type(k) == 'number' and k < seq - 16 then
      st.snaps[k] = nil
    end
  end
end

local function finish_capture_attempt(pane, req_id, claim_path, res_path, req, attempt)
  local pid = tostring(pane:pane_id())
  local st = state_for(pane)
  local function finish(fields)
    os.remove(claim_path)
    if not fields then
      return
    end
    fields.request_id = req_id
    write_file_atomic(res_path, wezterm.json_encode(fields))
  end
  if req.session_id ~= st.session_id or req.seq ~= st.done_seq then
    debug_log('serve_capture stale session/seq: ' .. wezterm.json_encode({
      req_sess = req.session_id, st_sess = st.session_id, req_seq = req.seq, st_seq = st.done_seq,
    }))
    finish(nil)
    return
  end
  local s = st.snaps and st.snaps[req.seq] or nil
  debug_log('serve lookup ' .. wezterm.json_encode({ attempt = attempt, has_s = s ~= nil, req_seq = req.seq, keys = (function() local ks = {} for k, _ in pairs(st.snaps or {}) do table.insert(ks, tostring(k)) end return ks end)() }))
  if s and s.session_id == req.session_id then
    local out = tostring(s.output or '')
    local truncated = false
    if #out > 262144 then
      out = out:sub(1, 262144)
      truncated = true
    end
    local cap = s.capture or 'partial'
    if truncated then cap = 'partial' end
    finish({
      instance_id = instance_id,
      pane_id = pid,
      session_id = req.session_id,
      seq = req.seq,
      output = out,
      capture = cap,
      truncated = truncated,
    })
    return
  end
  if attempt < 18 then
    wezterm.time.call_after(0.08, function()
      local okc, errc = pcall(finish_capture_attempt, pane, req_id, claim_path, res_path, req, attempt + 1)
      if not okc then
        os.remove(claim_path)
        wezterm.log_error('aigentum capture retry error: ' .. tostring(errc))
      end
    end)
    return
  end
  local out, cap = extract_output(pane, nil, true)
  finish({
    instance_id = instance_id,
    pane_id = pid,
    session_id = req.session_id,
    seq = req.seq,
    output = out,
    capture = cap,
    truncated = false,
  })
end

local function serve_capture(pane, value)
  if bridge_dir == '' then
    return
  end
  local req_id = decode_token(value, '^[A-Za-z0-9_%-]+$', 16, 64)
  if not req_id then
    return
  end
  local req_path = bridge_dir .. '/req_' .. req_id .. '.json'
  local claim_path = bridge_dir .. '/claimed_' .. req_id .. '.json'
  local res_path = bridge_dir .. '/res_' .. req_id .. '.json'
  if not os.rename(req_path, claim_path) then
    debug_log('serve_capture rename failed req_path=' .. req_path)
    return
  end
  local function finish(fields)
    os.remove(claim_path)
    if not fields then
      return
    end
    fields.request_id = req_id
    write_file_atomic(res_path, wezterm.json_encode(fields))
  end
  local raw = read_file(claim_path)
  if not raw or #raw > 65536 then
    finish(nil)
    return
  end
  local ok, req = pcall(wezterm.json_parse, raw)
  if not ok or type(req) ~= 'table' then
    finish(nil)
    return
  end
  local pid = tostring(pane:pane_id())
  local st = state_for(pane)
  local now_ms = os.time() * 1000
  if req.v ~= 1 or req.request_id ~= req_id or req.instance_id ~= instance_id
      or req.pane_id ~= pid or req.session_id ~= st.session_id
      or type(req.seq) ~= 'number' or req.seq <= 0 or req.seq ~= st.done_seq
      or math.abs(now_ms - tonumber(req.created_ms or 0)) > 60000 then
    debug_log('serve_capture mismatch: ' .. wezterm.json_encode({
      req_v = req.v, req_rid = req.request_id, req_id = req_id, req_inst = req.instance_id, inst = instance_id,
      req_pane = req.pane_id, pid = pid, req_sess = req.session_id, st_sess = st.session_id,
      req_seq = req.seq, st_seq = st.done_seq, now_ms = now_ms, created_ms = req.created_ms,
    }))
    finish(nil)
    return
  end
  finish_capture_attempt(pane, req_id, claim_path, res_path, req, 1)
end

local known_windows = {}

local function remember_window(window)
  if not window then return end
  local okid, wid = pcall(function() return window:window_id() end)
  local key = (okid and wid ~= nil) and tostring(wid) or tostring(window)
  known_windows[key] = window
  return key
end

wezterm.on('user-var-changed', function(window, pane, name, value)
  remember_window(window)
  local ok, err = pcall(function()
    if name == 'ag_session' then
      local sid = decode_token(value, '^[0-9a-f]+$', 16, 48)
      if sid then
        state_for(pane).session_id = sid
      end
    elseif name == 'ag_done_seq' then
      local sq = decode_token(value, '^%d+$', 1, 12)
      if sq then
        state_for(pane).done_seq = tonumber(sq) or 0
      end
    elseif name == 'ag_seq_snap' then
      local sq = decode_token(value, '^%d+$', 1, 12)
      if sq then
        local snap_seq = tonumber(sq) or 0
        if snap_seq > 0 then
          wezterm.time.call_after(0.06, function()
            local oks, errs = pcall(snapshot_command_output, pane, snap_seq)
            if not oks then
              wezterm.log_error('aigentum snapshot error: ' .. tostring(errs))
            end
          end)
        end
      end
    elseif name == 'ag_capture_req' then
      wezterm.time.call_after(0.02, function()
        local okc, errc = pcall(serve_capture, pane, value)
        if not okc then
          wezterm.log_error('aigentum capture error: ' .. tostring(errc))
        end
      end)
    elseif name == 'ag_test_echo' and settings.test_harness then
      local pid = tostring(pane:pane_id())
      write_file_atomic(bridge_dir .. '/echo_' .. pid .. '.txt', tostring(value))
    end
  end)
  if not ok then
    wezterm.log_error('aigentum user-var handler error: ' .. tostring(err))
  end
end)

local function cwd_from_pane(pane)
  local ok, cwd = pcall(function() return pane:get_current_working_dir() end)
  if not ok or not cwd or cwd == '' then
    return settings.cwd
  end
  local s = tostring(cwd)
  local p = s:match('^file://[^/]*(/.+)$') or s:match('^file://(.+)$') or s
  p = p:gsub('%%(%x%x)', function(h) return string.char(tonumber(h, 16)) end)
  if wezterm.target_triple and wezterm.target_triple:find('windows') then
    if p:sub(1, 3) == '/C:' or p:sub(1, 3):match('^/[A-Za-z]:$') or p:sub(1, 2) == '/' and p:sub(3, 3) == ':' then
      p = p:sub(2)
    end
    p = p:gsub('/', '\\')
  end
  return p
end

local function spawn_in_window(window, pane, kind)
  local cwd = cwd_from_pane(pane)
  local ok_fs = io.open(cwd, 'r')
  if ok_fs then
    ok_fs:close()
  else
    cwd = settings.cwd
    window:toast_notification('AIgentum', '无法读取当前目录，已回退到初始目录', nil, 4000)
  end
  local args = settings.default_prog
  local act
  if kind == 'tab' then
    act = wezterm.action.SpawnCommandInNewTab({ args = args, cwd = cwd })
  elseif kind == 'right' then
    act = wezterm.action.SplitPane({ args = args, cwd = cwd, direction = 'Right', size = 0.5 })
  else
    act = wezterm.action.SplitPane({ args = args, cwd = cwd, direction = 'Down', size = 0.5 })
  end
  window:perform_action(act, pane)
end

local function cwd_keys()
  if settings.shell_supported == false then
    return {}
  end
  return {
    { key = 't', mods = 'CTRL|SHIFT', action = wezterm.action_callback(function(w, p) spawn_in_window(w, p, 'tab') end) },
    { key = 't', mods = 'ALT|SHIFT', action = wezterm.action_callback(function(w, p) spawn_in_window(w, p, 'tab') end) },
    { key = '"', mods = 'CTRL|SHIFT', action = wezterm.action_callback(function(w, p) spawn_in_window(w, p, 'right') end) },
    { key = '%', mods = 'CTRL|SHIFT', action = wezterm.action_callback(function(w, p) spawn_in_window(w, p, 'down') end) },
    { key = 'd', mods = 'ALT|SHIFT', action = wezterm.action_callback(function(w, p) spawn_in_window(w, p, 'down') end) },
  }
end
config.keys = cwd_keys()

local function right_click(window, pane)
  local text = window:get_selection_text_for_pane(pane)
  if text and text ~= '' then
    window:perform_action(wezterm.action.CopyTo('Clipboard'), pane)
    window:perform_action(wezterm.action.ClearSelection, pane)
  else
    window:perform_action(wezterm.action.PasteFrom('Clipboard'), pane)
  end
end

-- A quick copy followed by paste can register as a double-click.
config.mouse_bindings = {}
local clipboard_action = wezterm.action_callback(right_click)
for streak = 1, 3 do
  table.insert(config.mouse_bindings, {
    event = { Down = { streak = streak, button = 'Right' } },
    mods = 'NONE', mouse_reporting = false, action = clipboard_action,
  })
end

local last_cfg_raw = {}
local last_bad_raw = nil
local warned_theme = false
if settings.shell_supported == false then
  local warned_shell = false
  wezterm.on('update-status', function(window, pane)
    if not warned_shell then
      warned_shell = true
      window:toast_notification('AIgentum', '当前 Shell 未启用助手集成，普通终端功能可用。可指定 Bash 或 Zsh。', nil, 8000)
    end
  end)
end
if not settings.appearance or settings.appearance.scheme ~= 'dark' and settings.appearance.scheme ~= 'light' then
  local _, _, _, w = build_overrides(settings.appearance)
  if w then
    warned_theme = true
    wezterm.on('window-config-reloaded', function(window)
      window:toast_notification('AIgentum', w, nil, 6000)
    end)
  end
end

local function hot_reload_config(window)
  if not window or not settings.config_path or type(settings.config_path) ~= 'string' then
    return
  end
  local raw = read_file(settings.config_path)
  local key = remember_window(window)
  if raw == nil or raw == (last_cfg_raw[key] or initial_raw) then
    return
  end
  local ok, data = pcall(wezterm.json_parse, raw)
  if ok and type(data) == 'table' and (data.version == nil or data.version == 1)
      and (data.appearance == nil or type(data.appearance) == 'table') then
    local ov, accent, sname, warn = build_overrides(data.appearance)
    local sok, serr = pcall(function() window:set_config_overrides(ov) end)
    if not sok then
      debug_log('set_config_overrides failed: ' .. tostring(serr))
      return
    end
    current_accent = accent
    current_scheme_name = sname
    last_cfg_raw[key] = raw
    last_bad_raw = nil
    if bridge_dir ~= '' then
      if not write_file_atomic(bridge_dir .. '/accent', accent) then
        debug_log('accent write failed: ' .. tostring(accent))
      end
    end
    if warn and not warned_theme then
      warned_theme = true
      window:toast_notification('AIgentum', warn, nil, 5000)
    end
  else
    if last_bad_raw ~= raw then
      last_bad_raw = raw
      window:toast_notification('AIgentum', '配置格式有误，已保留上次有效主题与设置', nil, 5000)
    end
  end
end

wezterm.on('update-status', function(window, pane)
  hot_reload_config(window)
end)

-- update-status pauses on unfocused windows; a timer-driven poll keeps theme hot reload working there too.
local function theme_poll_tick()
  local alive = {}
  local n = 0
  for k, w in pairs(known_windows) do
    local ok = pcall(hot_reload_config, w)
    if ok and n < 16 then
      alive[k] = w
      n = n + 1
    end
  end
  known_windows = alive
  wezterm.time.call_after(0.8, theme_poll_tick)
end
wezterm.time.call_after(0.8, theme_poll_tick)

if settings.test_harness and settings.harness_config then
  local hf, lerr = loadfile(settings.test_harness)
  if not hf then
    wezterm.log_error('aigentum harness load error: ' .. tostring(lerr))
  else
    local hok, hret = pcall(hf, settings, wezterm, settings.harness_config, right_click)
    if not hok then
      wezterm.log_error('aigentum harness failed: ' .. tostring(hret))
    elseif type(hret) == 'table' then
      for k, v in pairs(hret) do
        config[k] = v
      end
    end
  end
end

return config
