# `readis` - a program for reading and feeding AIS data

`readais` is a program that decodes AIS data from Software Defined Radio (SDR) sources and outputs AIVDM / AIVDO messages.

It is an alternative to the venerable `rtl_ais`, and a spiritual peer to programs like `readsb`.

## Design goals

I started this project with a few design goals.

* **Modern and portable.** I wanted a modern and portable program I could run on Linux devices like Raspberry Pi and Mac OS X.
* **Written in Go.** Mostly out of personal preference but also to take advantage of its rich package ecosystem, I wanted to write something in Go.
* **Built for modern applications.** I want to feed AIS data somewhere, and so I wanted a base protocol reader/decoder written with on-device modularity in mind. The protocol buffer based systems found in the ADS-B world were an inspiration.
* **Good tests.** I am learning, especially about the AIS protocol, so good tests and unittests are important to aid in that understanding.

## Overall design

`readais` operates either in the foreground (default), or as a daemon which can be connected to over a local or TCP socket.

The program listens to a configurable input device, and streams AIVDM / AIVDO messages through `stdout` (foreground mode only) and over the socket.

## Open questions

* Message output mode: Should we emit ASCII sentences, json/jsonl, protobufs, or some/any combination of these? I have a memory that some more modern ADS-B programs use protobufs; what are the benfits?
* Is there an existing `go` wrapper for the rtl stuff or do we need to build that too?

## License

MIT. See [LICENSE.txt](LICENSE.txt).
