# AIgentum interactive bash bootstrap (passed via --rcfile).
# Loads standard non-login interactive init files once, then attaches the adapter.
if [[ $- == *i* ]]; then
  if [[ -f /etc/bash.bashrc ]]; then
    . /etc/bash.bashrc
  elif [[ -f /etc/bashrc ]]; then
    . /etc/bashrc
  fi
  if [[ -n "${HOME:-}" && -f "$HOME/.bashrc" ]]; then
    . "$HOME/.bashrc"
  fi
  if [[ -n "${AIGENTUM_ASSETS_DIR:-}" && -r "$AIGENTUM_ASSETS_DIR/shell/ag.bash" ]]; then
    . "$AIGENTUM_ASSETS_DIR/shell/ag.bash"
  fi
fi
