#!/bin/sh
exec kitty --class arken \
    --override 'map=ctrl+v paste_from_clipboard' \
    --override 'map=ctrl+shift+v no_op' \
    -- "$1"
