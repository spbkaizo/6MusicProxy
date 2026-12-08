# Overview 
This is a small utility which basically creates a web server, which you can connect
to on http://hostname:8888/6MusicProxy/index.m3u8 which keeps a local copy of the current HLS
stream from 6 Music.

This basically reduces the load on the BBC servers, if you have multirooms connecting
to the upstream stream.  It keeps the newest few segments in memory and generates
index.m3u8 from them.  Nothing is written to disk; logs go to stderr.

I've had this running about a year, its pretty stable and handles router reboots well,
if the rooter reboots in a short time then you should not hear any breaks in the streams
which used to drive me mad!

# Running

    6MusicProxy [-listen :8888] [-source <upstream media playlist URL>]

Run it as an unprivileged user under a supervisor (systemd, docker).

# Docker 

There is an alpha quality docker image.
