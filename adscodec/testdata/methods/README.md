# Method calls, encoded independently

`ads-interop_v0.10.0_calls.txt` is the output of `python3 scripts/fixture.py calls` of [ads-interop](https://github.com/otfabric/ads-interop) v0.10.0 (commit 217a80897129436163b35b800531d4f1431fd80b), byte for byte. That encoder is written in Python, from the published sizes of the IEC 61131-3 types, and shares no code with this module or with a library it is compared with.

Each line has a type, a method, the inputs and the result in hexadecimal; `-` stands for no bytes. The values are those of `fixtures/methods/fixture.json` there, which `TestMethodCodec` repeats. Do not edit the file: run the command again.
