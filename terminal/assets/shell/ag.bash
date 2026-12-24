# AIgentum Bash adapter. Sourced only in interactive shells via the --rcfile wrapper.
if [[ $- != *i* ]]; then
  return 0 2>/dev/null || true
fi
if [[ -n "${__AG_BASH_LOADED:-}" ]]; then
  return 0 2>/dev/null || true
fi
__AG_BASH_LOADED=1

# Git Bash launched from the desktop may count UTF-8 bytes even when
# "locale charmap" reports UTF-8. Check Bash itself after the user's rc,
# before Readline edits a line or the Enter guard slices its prefix.
if [[ $OSTYPE == msys* ]]; then
  __ag_utf8_probe='中：'
  if (( ${#__ag_utf8_probe} != 2 )); then
    if [[ -n ${LC_ALL:-} ]]; then
      export LC_ALL=C.UTF-8
    else
      export LC_CTYPE=C.UTF-8
    fi
  fi
  unset __ag_utf8_probe
  bind 'set byte-oriented off' 2>/dev/null || true
fi

# Required so returning 1 from the DEBUG trap actually skips a blocked command.
shopt -s extdebug 2>/dev/null || true

# Detect Bash >= 4 (READLINE_LINE / READLINE_POINT support).
if (( BASH_VERSINFO[0] < 4 )); then
  __AG_UNSUPPORTED_REASON="Bash 版本过旧（需 >= 4），已保留普通终端"
fi

__ag_json_escape() {
  local s=${!1-}
  s=${s//\\/\\\\}
  s=${s//\"/\\\"}
  s=${s//$'\n'/\\n}
  s=${s//$'\r'/\\r}
  s=${s//$'\t'/\\t}
  if [[ $s == *[$'\x01'-$'\x08'$'\x0b'-$'\x1f'$'\x7f']* ]]; then
    local LC_ALL=C c out= i ch
    for ((i=0; i<${#s}; i++)); do
      ch=${s:i:1}
      case $ch in
        $'\x01'|$'\x02'|$'\x03'|$'\x04'|$'\x05'|$'\x06'|$'\x07'|$'\x08'|$'\x0b'|$'\x0c'|$'\x0e'|$'\x0f'|$'\x10'|$'\x11'|$'\x12'|$'\x13'|$'\x14'|$'\x15'|$'\x16'|$'\x17'|$'\x18'|$'\x19'|$'\x1a'|$'\x1b'|$'\x1c'|$'\x1d'|$'\x1e'|$'\x1f'|$'\x7f') continue ;;
      esac
      out+=$ch
    done
    s=$out
  fi
  printf -v "$1" '%s' "$s"
}

__ag_b64() {
  local s=$1 LC_ALL=C i c1 c2 c3 a b c d out=
  local alpha="ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
  for ((i=0; i<${#s}; i+=3)); do
    printf -v c1 '%d' "'${s:i:1}"
    if (( i + 1 < ${#s} )); then printf -v c2 '%d' "'${s:i+1:1}"; else c2=0; fi
    if (( i + 2 < ${#s} )); then printf -v c3 '%d' "'${s:i+2:1}"; else c3=0; fi
    a=$(( c1 >> 2 ))
    b=$(( ((c1 & 3) << 4) | (c2 >> 4) ))
    c=$(( ((c2 & 15) << 2) | (c3 >> 6) ))
    d=$(( c3 & 63 ))
    out+=${alpha:a:1}${alpha:b:1}
    if (( i + 1 < ${#s} )); then out+=${alpha:c:1}; else out+='='; fi
    if (( i + 2 < ${#s} )); then out+=${alpha:d:1}; else out+='='; fi
  done
  __AG_B64_OUT=$out
}

__ag_osc() {
  [[ -e /dev/tty ]] || return 0
  printf '%s' "$1" > /dev/tty 2>/dev/null || true
}

__ag_hex_id() {
  printf -v __AG_HEX_OUT '%08x%06x%08x' "$((BASHPID & 0xffffffff))" "$((RANDOM))" "$(( (${EPOCHREALTIME%.*} ^ 0x5bd1e995) & 0xffffffff ))"
  __AG_HEX_OUT+="${RANDOM}"
}

# Cache MSYS temp target once at startup; never fork cygpath per prompt.
__AG_CYG_TMP_MIXED=''
if [[ -n "${MSYSTEM:-}" || "${OSTYPE:-}" == msys* ]] && command -v cygpath >/dev/null 2>&1; then
  __AG_CYG_TMP_MIXED=$(cygpath -m /tmp 2>/dev/null || true)
  __AG_CYG_TMP_MIXED=${__AG_CYG_TMP_MIXED%/}
fi

__ag_record_cwd() {
  __AG_CWD_OUT=$PWD
  if [[ -n "${MSYSTEM:-}" || "${OSTYPE:-}" == msys* ]]; then
    case $PWD in
      /[a-zA-Z]) __AG_CWD_OUT="${PWD:1:1}:/" ;;
      /[a-zA-Z]/*)
        local drv=${PWD:1:1}
        __AG_CWD_OUT="${drv^^}:${PWD:2}"
        ;;
      /tmp)
        [[ -n "$__AG_CYG_TMP_MIXED" ]] && __AG_CWD_OUT=$__AG_CYG_TMP_MIXED
        ;;
      /tmp/*)
        [[ -n "$__AG_CYG_TMP_MIXED" ]] && __AG_CWD_OUT="${__AG_CYG_TMP_MIXED}${PWD:4}"
        ;;
    esac
  fi
}

__ag_set_session_info() {
  __ag_hex_id; __AG_SESSION="$__AG_HEX_OUT"
  __AG_SEQ=0
  __AG_DONE_SEQ=0
  __AG_DIRTY=0
  __AG_AT_PS1=1
  __AG_IN_HOOK=0
  __AG_CONTINUATION=0
  __AG_ENTER_LINE=
  __AG_BLOCK_MULTILINE=0
}

__ag_write_last() {
  [[ -n "${AIGENTUM_BRIDGE_DIR:-}" ]] || return 0
  local pane="${WEZTERM_PANE:-0}"
  case $pane in ''|*[!0-9]*) pane=0 ;; esac
  local cwd=$__AG_PENDING_CWD cmd=$__AG_PENDING_CMD
  __ag_json_escape cwd
  __ag_json_escape cmd
  local rc_json=${__AG_LAST_RC:-null}
  local out="$AIGENTUM_BRIDGE_DIR/last_${__AG_SESSION}.json"
  printf '{"v":1,"session_id":"%s","pane_id":"%s","seq":%d,"shell":"bash","cwd":"%s","command":"%s","exit_code":%s,"output":"","capture":"complete","truncated":false}\n' \
    "$__AG_SESSION" "$pane" "$__AG_DONE_SEQ" "$cwd" "$cmd" "$rc_json" > "$out" 2>/dev/null || true
}

__ag_emit_sync() {
  __ag_b64 "$__AG_SESSION"
  __ag_osc $'\033]1337;SetUserVar=ag_session='"$__AG_B64_OUT"$'\007'
  __ag_b64 "$__AG_DONE_SEQ"
  __ag_osc $'\033]1337;SetUserVar=ag_done_seq='"$__AG_B64_OUT"$'\007'
}

__ag_precmd() {
  local rc=${1-$?}
  __AG_LAST_RC=$rc
  local ran=0
  if [[ -n "${AIGENTUM_BRIDGE_DIR:-}" && -n "${__AG_SESSION:-}" ]]; then
    command rm -f -- "$AIGENTUM_BRIDGE_DIR"/action_${__AG_SESSION}_*.kv 2>/dev/null || true
  fi
  if [[ "${__AG_DIRTY:-0}" == 1 ]]; then
    __AG_DONE_SEQ=$__AG_SEQ
    __ag_write_last
    __AG_DIRTY=0
    ran=1
  fi
  __AG_AT_PS1=1
  __AG_CONTINUATION=0
  __AG_ENTER_LINE=
  __AG_BLOCK_MULTILINE=0
  __ag_emit_sync
  __ag_osc $'\033]133;D;'"$rc"$'\007'
  if [[ "$ran" == 1 ]]; then
    __ag_b64 "$__AG_DONE_SEQ"
    __ag_osc $'\033]1337;SetUserVar=ag_seq_snap='"$__AG_B64_OUT"$'\007'
  fi
  return "$rc"
}

__ag_preexec() {
  [[ "${__AG_IN_HOOK:-0}" == 1 ]] && return 0
  [[ "${BASH_SUBSHELL:-0}" == 0 ]] || return 0
  # extdebug enables functrace: skip commands executed inside functions (including __ag_precmd internals).
  (( ${#FUNCNAME[@]} <= 1 )) || return 0
  local b=${BASH_COMMAND-}
  case $b in
    __ag_*|''|PROMPT_COMMAND*|return|"trap -p"*) return 0 ;;
  esac
  # Hard safety net: a leading fullwidth prefix (e.g. pasted then accepted) must never run as a shell command.
  if [[ "${__AG_BLOCK_MULTILINE:-0}" == 1 ]]; then
    return 1
  fi
  if [[ "${__AG_AT_PS1:-0}" == 1 && ( "$b" == "："* || "$b" == "？"* ) ]]; then
    __AG_IN_HOOK=1
    __AG_AT_PS1=0
    __AG_BLOCK_MULTILINE=1
    __ag_run_helper_text "${b:0:1}" "${b:1}"
    READLINE_LINE=
    READLINE_POINT=0
    __AG_IN_HOOK=0
    return 1
  fi
  if [[ "${__AG_AT_PS1:-0}" == 1 ]]; then
    __AG_AT_PS1=0
    __AG_SEQ=$(( ${__AG_SEQ:-0} + 1 ))
    __ag_record_cwd
    __AG_PENDING_CWD=$__AG_CWD_OUT
    if [[ -n "${__AG_ENTER_LINE:-}" ]]; then
      __AG_PENDING_CMD=$__AG_ENTER_LINE
    else
      __AG_PENDING_CMD=$b
    fi
    __AG_ENTER_LINE=
    __AG_DIRTY=1
  fi
  __ag_osc $'\033]133;C\007'
  return 0
}

__ag_read_kv_action() {
  local file=$1 line
  __AG_A_KIND= __AG_A_PANE= __AG_A_SESSION= __AG_A_NONCE= __AG_A_TEXT=
  [[ -f $file ]] || return 1
  while IFS= read -r line || [[ -n $line ]]; do
    case $line in
      kind=*) __AG_A_KIND=${line#kind=} ;;
      pane=*) __AG_A_PANE=${line#pane=} ;;
      session=*) __AG_A_SESSION=${line#session=} ;;
      nonce=*) __AG_A_NONCE=${line#nonce=} ;;
      text=*) __AG_A_TEXT=${line#text=} ;;
      +*) __AG_A_TEXT+=$'\n'${line#+} ;;
    esac
  done < "$file"
  local _try
  for _try in 1 2 3 4 5 6 7 8 9 10; do
    command rm -f -- "$file" 2>/dev/null && break
    [[ -f $file ]] || break
    sleep 0.05 2>/dev/null || true
  done
  [[ "$__AG_A_PANE" == "${WEZTERM_PANE:-0}" && "$__AG_A_SESSION" == "$__AG_SESSION" && "$__AG_A_NONCE" == "$__AG_NONCE" ]] || return 1
  return 0
}

__ag_call_exec() {
  # args: mode nonce draft_file（draft_file 内含完整回车行，首字符为全角 ：或 ？）
  local mode=$1 nonce=$2 draft=$3
  local action_file="$AIGENTUM_BRIDGE_DIR/action_${__AG_SESSION}_${nonce}.kv"
  __AG_NONCE=$nonce
  if [[ -z "${__AG_STTY_SAV_INIT:-}" ]]; then
    __AG_STTY_SAV_INIT=1
    __AG_STTY_SAV=$(stty -g 2>/dev/null || true)
  fi
  if [[ -n "${__AG_STTY_SAV:-}" ]]; then
    # readline may leave VMIN=0/nonblocking mode which makes native helper stdin see immediate EOF.
    stty -icanon -echo -isig -ixon min 1 time 0 2>/dev/null || true
  fi
  local accent=${AG_ACCENT:-#7dcfff}
  if [[ -r "$AIGENTUM_BRIDGE_DIR/accent" ]]; then IFS= read -r accent < "$AIGENTUM_BRIDGE_DIR/accent" || true; fi
  local -a dargs=()
  [[ -n "$draft" ]] && dargs=(--draft-file "$draft")
  __ag_record_cwd
  local helper_cwd=$__AG_CWD_OUT
  # Inherit bash's own fds so helper reads the exact stream readline was reading.
  AIGENTUM_SESSION="$__AG_SESSION" AIGENTUM_PANE_ID="${WEZTERM_PANE:-0}" \
    AIGENTUM_COLS="${COLUMNS:-}" AIGENTUM_ROWS="${LINES:-}" AIGENTUM_ACCENT="$accent" \
    "$AIGENTUM_AG_BIN" __exec --mode "$mode" --nonce "$nonce" --action-file "$action_file" \
      "${dargs[@]}" --cwd "$helper_cwd"
  local rc=$?
  if [[ -n "${__AG_STTY_SAV:-}" ]]; then stty "$__AG_STTY_SAV" 2>/dev/null || true; fi
  [[ -n "$draft" && -f "$draft" ]] && command rm -f -- "$draft" 2>/dev/null || true
  if __ag_read_kv_action "$action_file"; then
    case $__AG_A_KIND in
      fill)
        if [[ -n "$__AG_A_TEXT" && "$__AG_A_TEXT" != *$'\r'* ]]; then
          READLINE_LINE=$__AG_A_TEXT
          READLINE_POINT=${#READLINE_LINE}
        fi
        ;;
    esac
  fi
  return "$rc"
}

__ag_run_helper_text() {
  local prefix=$1 rest=$2
  __ag_hex_id
  local draft="$AIGENTUM_BRIDGE_DIR/draft_${__AG_SESSION}_${__AG_HEX_OUT}.txt"
  printf '%s%s' "$prefix" "$rest" > "$draft" 2>/dev/null || return 0
  __ag_hex_id
  local mode=ask
  [[ "$prefix" == "？" ]] && mode=diagnose
  __ag_call_exec "$mode" "$__AG_HEX_OUT" "$draft"
}

__ag_nop() { :; }

__ag_enter_guard() {
  __AG_IN_HOOK=1
  local post=$'\x188'
  local trimmed=${READLINE_LINE//[[:space:]]/}
  if [[ "${__AG_UNSUPPORTED_REASON:-}" == "" && "${__AG_AT_PS1:-0}" == 1 && "${__AG_CONTINUATION:-0}" == 0 && ( "$READLINE_LINE" == "："* || "$READLINE_LINE" == "？"* ) ]]; then
    bind -x "\"$post\": __ag_nop" 2>/dev/null || true
    local pfx=${READLINE_LINE:0:1} body=${READLINE_LINE:1}
    READLINE_LINE=
    READLINE_POINT=0
    __ag_run_helper_text "$pfx" "$body"
  else
    bind "\"$post\": accept-line" 2>/dev/null || true
    if [[ -n "$trimmed" ]]; then
      __AG_ENTER_LINE=$READLINE_LINE
      __AG_CONTINUATION=1
    fi
  fi
  __AG_IN_HOOK=0
}

# Install prompt hooks without destroying user's PROMPT_COMMAND (array or string).
# Wrap all prompt work in one function so user PROMPT_COMMAND items run with __AG_IN_HOOK=1
# and __AG_AT_PS1 is restored last (their internal commands must not be treated as shell input).
# Git Bash \h 在中文 Windows 主机名下吐出 GBK 字节，UTF-8 终端下变成 ̨ʽ□□ 等乱码。
# 用 UTF-8 主机名（优先 Go 宽字符 API 传入的 AG_HOSTNAME_UTF8，回退 MSYS 已转 UTF-8 的 COMPUTERNAME）
# 替换 PS1 中的 \h 与 \H；pattern 变量必须拼成真正的两字符 \h（bs='\'）再加双引号，
# 否则两反斜杠变量被引号包住后不会二次解转义、匹配不到 \h。
__ag_fix_ps1_hostname() {
  local __ag_bs='\' __ag_ph __ag_pH
  __ag_ph="${__ag_bs}h"
  __ag_pH="${__ag_bs}H"
  local __ag_hval="${AG_HOSTNAME_UTF8:-$COMPUTERNAME}"
  [[ -z "$__ag_hval" ]] && return 0
  PS1="${PS1//"$__ag_ph"/"$__ag_hval"}"
  PS1="${PS1//"$__ag_pH"/"$__ag_hval"}"
}

__ag_fix_ps1_hostname
__AG_USER_PS1=$PS1
__AG_USER_PROMPT_COMMAND=()
if [[ -v 'PROMPT_COMMAND[1]' ]]; then
  __AG_USER_PROMPT_COMMAND=("${PROMPT_COMMAND[@]}")
elif [[ -n "${PROMPT_COMMAND:-}" ]]; then
  __AG_USER_PROMPT_COMMAND=("$PROMPT_COMMAND")
fi

__ag_prompt_wrap() {
  local __ag_prompt_rc=$?
  __AG_IN_HOOK=1
  __ag_precmd "$__ag_prompt_rc"
  local __ag_pc_item
  for __ag_pc_item in "${__AG_USER_PROMPT_COMMAND[@]}"; do
    eval "$__ag_pc_item"
  done
  # 用户 PROMPT_COMMAND 若每次重写了含 \h 的 PS1，这里同样兜底修正（幂等）
  __ag_fix_ps1_hostname
  __AG_AT_PS1=1
  __AG_CONTINUATION=0
  __AG_IN_HOOK=0
  return "$__ag_prompt_rc"
}
PROMPT_COMMAND=(__ag_prompt_wrap)

__AG_OSC_A=$'\033]133;A\007'
__AG_OSC_B=$'\033]133;B\007'
PS1='\[\033]133;A\007\]'"$__AG_USER_PS1"'\[\033]133;B\007\]'

trap '__ag_preexec' DEBUG

__ag_install_readline() {
  local pre=$'\x187' post=$'\x188' cr=$'\r' lf=$'\n' m spec
  bind 'set enable-bracketed-paste on' 2>/dev/null || true
  m="$pre$post"
  if [[ $# -gt 0 ]]; then
    bind -m "$1" -x "\"$pre\": __ag_enter_guard" 2>/dev/null || true
    bind -m "$1" "\"$post\": accept-line" 2>/dev/null || true
    bind -m "$1" "\"$cr\": \"$m\"" 2>/dev/null || true
    bind -m "$1" "\"$lf\": \"$m\"" 2>/dev/null || true
  else
    bind -x "\"$pre\": __ag_enter_guard" 2>/dev/null || true
    bind "\"$post\": accept-line" 2>/dev/null || true
    bind "\"$cr\": \"$m\"" 2>/dev/null || true
    bind "\"$lf\": \"$m\"" 2>/dev/null || true
  fi
}
__ag_install_readline
__ag_install_readline emacs
__ag_install_readline vi-insert

# 全角 ：/？ 不绑定按键，输入时就是普通字符；仅在回车提交时由 __ag_enter_guard 识别行首前缀。

__ag_set_session_info
