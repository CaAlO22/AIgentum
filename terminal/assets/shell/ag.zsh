# AIgentum Zsh adapter. Sourced after user's .zshrc inside wrapper ZDOTDIR.
[[ -o interactive ]] || return 0
[[ -n "${__AG_ZSH_LOADED:-}" ]] && return 0
(( ZSH_SUBSHELL == 0 )) || return 0
__AG_ZSH_LOADED=1

if ! zmodload zsh/parameter 2>/dev/null; then
  return 0
fi

__ag_json_escape() {
  local s=${(P)1}
  s=${s//\\/\\\\}
  s=${s//\"/\\\"}
  s=${s//$'\n'/\\n}
  s=${s//$'\r'/\\r}
  s=${s//$'\t'/\\t}
  : "${(P)1::=$s}"
}

__ag_zsh_ord() {
  # Inputs are hex digits and decimal digits only.
  local ch=$1 hex="0123456789abcdef" p
  p=${hex[(i)$ch]}
  if (( p >= 1 && p <= 10 )); then
    __AG_ORD=$(( p + 47 ))
  elif (( p >= 11 && p <= 16 )); then
    __AG_ORD=$(( p + 86 ))
  else
    __AG_ORD=0
  fi
}

__ag_b64() {
  local s=$1 LC_ALL=C i c1 c2 c3 a b c d out=
  local alpha="ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
  for ((i=0; i<${#s}; i+=3)); do
    __ag_zsh_ord "${s[i+1]}"; c1=$__AG_ORD
    if (( i + 1 < ${#s} )); then __ag_zsh_ord "${s[i+2]}"; c2=$__AG_ORD; else c2=0; fi
    if (( i + 2 < ${#s} )); then __ag_zsh_ord "${s[i+3]}"; c3=$__AG_ORD; else c3=0; fi
    a=$(( c1 >> 2 ))
    b=$(( ((c1 & 3) << 4) | (c2 >> 4) ))
    c=$(( ((c2 & 15) << 2) | (c3 >> 6) ))
    d=$(( c3 & 63 ))
    out+=${alpha[a+1]}${alpha[b+1]}
    if (( i + 1 < ${#s} )); then out+=${alpha[c+1]}; else out+='='; fi
    if (( i + 2 < ${#s} )); then out+=${alpha[d+1]}; else out+='='; fi
  done
  __AG_B64_OUT=$out
}

__ag_osc() {
  [[ -w /dev/tty ]] || return 0
  printf '%s' "$1" > /dev/tty 2>/dev/null || true
}

__ag_hex_id() {
  __AG_HEX_OUT=$(printf '%08x%06x%08x%x' $$ $RANDOM $EPOCHSECONDS $RANDOM)
}

__ag_emit_sync() {
  __ag_b64 "$__AG_SESSION"
  __ag_osc $'\033]1337;SetUserVar=ag_session='"$__AG_B64_OUT"$'\007'
  __ag_b64 "$__AG_DONE_SEQ"
  __ag_osc $'\033]1337;SetUserVar=ag_done_seq='"$__AG_B64_OUT"$'\007'
}

__ag_precmd() {
  local rc=$?
  __AG_LAST_RC=$rc
  local ran=0
  if [[ -n "${AIGENTUM_BRIDGE_DIR:-}" && -n "${__AG_SESSION:-}" ]]; then
    command rm -f -- "$AIGENTUM_BRIDGE_DIR"/action_${__AG_SESSION}_*.kv 2>/dev/null || true
  fi
  if (( __AG_DIRTY )); then
    __AG_DONE_SEQ=$__AG_SEQ
    local pane=${WEZTERM_PANE:-0} cwd=$__AG_PENDING_CWD cmd=$__AG_PENDING_CMD
    [[ "$pane" == <-> ]] || pane=0
    __ag_json_escape cwd
    __ag_json_escape cmd
    if [[ -n "${AIGENTUM_BRIDGE_DIR:-}" ]]; then
      printf '{"v":1,"session_id":"%s","pane_id":"%s","seq":%d,"shell":"zsh","cwd":"%s","command":"%s","exit_code":%s,"output":"","capture":"complete","truncated":false}\n' \
        "$__AG_SESSION" "$pane" "$__AG_DONE_SEQ" "$cwd" "$cmd" "$rc" > "$AIGENTUM_BRIDGE_DIR/last_${__AG_SESSION}.json" 2>/dev/null || true
    fi
    __AG_DIRTY=0
    ran=1
  fi
  __AG_AT_PS1=1
  __AG_CONTINUATION=0
  __ag_emit_sync
  __ag_osc $'\033]133;D;'"$rc"$'\007'
  if (( ran )); then
    __ag_b64 "$__AG_DONE_SEQ"
    __ag_osc $'\033]1337;SetUserVar=ag_seq_snap='"$__AG_B64_OUT"$'\007'
  fi
  return "$rc"
}

__ag_preexec() {
  (( __AG_IN_HOOK )) && return 0
  local b=${1:-}
  [[ -z "$b" ]] && b=${2:-}
  __AG_AT_PS1=0
  __AG_SEQ=$(( __AG_SEQ + 1 ))
  __ag_helper_cwd
  __AG_PENDING_CWD=$__AG_CWD_OUT
  __AG_PENDING_CMD=$b
  __AG_DIRTY=1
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

# Convert MSYS paths like /c/... to native C:/... so Windows helper/runner os.Stat works.
__ag_helper_cwd() {
  __AG_CWD_OUT=$PWD
  if [[ -n "${MSYSTEM:-}" || "${OSTYPE:-}" == msys* ]] && command -v cygpath >/dev/null 2>&1; then
    local mixed=$(cygpath -m -- "$PWD" 2>/dev/null)
    [[ -n "$mixed" ]] && __AG_CWD_OUT=${mixed%/}
  fi
}

__ag_call_input() {
  local mode=$1 nonce=$2 draft=$3
  local action_file="$AIGENTUM_BRIDGE_DIR/action_${__AG_SESSION}_${nonce}.kv"
  __AG_NONCE=$nonce
  if [[ -z "${__AG_STTY_SAV_INIT:-}" ]]; then
    __AG_STTY_SAV_INIT=1
    __AG_STTY_SAV=$(stty -g 2>/dev/null || true)
  fi
  [[ -n "${__AG_STTY_SAV:-}" ]] && { stty -icanon -echo -isig -ixon min 1 time 0 2>/dev/null || true; }
  local accent=${AG_ACCENT:-#7dcfff}
  if [[ -r "$AIGENTUM_BRIDGE_DIR/accent" ]]; then IFS= read -r accent < "$AIGENTUM_BRIDGE_DIR/accent" || true; fi
  local -a dargs=()
  [[ -n "$draft" ]] && dargs=(--draft-file "$draft")
  __ag_helper_cwd
  local helper_cwd=$__AG_CWD_OUT
  AIGENTUM_SESSION="$__AG_SESSION" AIGENTUM_PANE_ID="${WEZTERM_PANE:-0}" AIGENTUM_COLS="${COLUMNS:-}" AIGENTUM_ROWS="${LINES:-}" AIGENTUM_ACCENT="$accent"     "$AIGENTUM_AG_BIN" __exec --mode "$mode" --nonce "$nonce" --action-file "$action_file"       "${dargs[@]}" --cwd "$helper_cwd"
  local rc=$?
  [[ -n "${__AG_STTY_SAV:-}" ]] && { stty "$__AG_STTY_SAV" 2>/dev/null || true; }
  [[ -n "$draft" && -f "$draft" ]] && { command rm -f -- "$draft" 2>/dev/null || true; }
  if __ag_read_kv_action "$action_file"; then
    if [[ "$__AG_A_KIND" == "fill" && -n "$__AG_A_TEXT" && "$__AG_A_TEXT" != *$'\r'* ]]; then
      BUFFER=$__AG_A_TEXT
      CURSOR=${#BUFFER}
    fi
  fi
  return $rc
}

__ag_run_helper_text() {
  local prefix=$1 rest=$2
  __ag_hex_id
  local draft="$AIGENTUM_BRIDGE_DIR/draft_${__AG_SESSION}_${__AG_HEX_OUT}.txt"
  printf '%s%s' "$prefix" "$rest" > "$draft" 2>/dev/null || return 0
  __ag_hex_id
  local mode=ask
  [[ "$prefix" == "？" ]] && mode=diagnose
  __ag_call_input "$mode" "$__AG_HEX_OUT" "$draft"
}

function ag-accept-line() {
  local trimmed=${BUFFER//[[:space:]]/}
  if [[ ( "$BUFFER" == "："* || "$BUFFER" == "？"* ) && "${__AG_AT_PS1:-0}" == 1 && "${__AG_CONTINUATION:-0}" == 0 ]]; then
    zle -I
    printf '\r\x1b[A\r\x1b[2K' > /dev/tty
    local pfx=${BUFFER[1]} body=${BUFFER[2,-1]}
    BUFFER=
    CURSOR=0
    __AG_IN_HOOK=1
    __ag_run_helper_text "$pfx" "$body"
    __AG_IN_HOOK=0
    __AG_AT_PS1=1
    zle -I
    zle reset-prompt
  else
    if [[ -n "$trimmed" ]]; then
      __AG_CONTINUATION=1
    fi
    zle .accept-line "$@"
  fi
}

autoload -Uz add-zsh-hook
add-zsh-hook precmd __ag_precmd
add-zsh-hook preexec __ag_preexec
precmd_functions=(__ag_precmd ${precmd_functions:#__ag_precmd})
preexec_functions=(__ag_preexec ${preexec_functions:#__ag_preexec})

PROMPT=$'%{\033]133;A\007%}'"$PROMPT"$'%{\033]133;B\007%}'

zle -N accept-line ag-accept-line
# 全角 ：/？ 不绑定按键，输入时原样 self-insert；仅由 accept-line 在回车提交时识别行首前缀。

__ag_hex_id
__AG_SESSION=$__AG_HEX_OUT
__AG_SEQ=0
__AG_DONE_SEQ=0
__AG_DIRTY=0
__AG_AT_PS1=1
__AG_CONTINUATION=0
__AG_IN_HOOK=0
