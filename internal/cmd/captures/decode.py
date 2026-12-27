# SPDX-License-Identifier: MIT
#
# Reads AMS/TCP frames, a number and the bytes in hexadecimal on a line, and writes what ads-async
# makes of each as a line of JSON. "captures generate" runs it in the image of
# ads-interop, where ads-async is installed.
import ctypes
import json
import sys

from ads_async import protocol


def fields(v, name, out):
    """Collects the fields of a structure, with numbers and hexadecimal text."""
    if isinstance(v, ctypes.Structure):
        for cls in reversed(type(v).__mro__):
            for field in cls.__dict__.get("_fields_", ()):
                if field[0].strip("_") != "data_start":
                    fields(getattr(v, field[0]), name + "." + field[0].strip("_"), out)
        if getattr(v, "data", None) is not None:
            fields(v.data, name + ".data", out)
    elif isinstance(v, (bytes, bytearray, memoryview, ctypes.Array)):
        out[name] = bytes(v).hex()
    else:
        out[name] = str(v)


for line in sys.stdin:
    number, data = line.split()
    frame = bytearray.fromhex(data)
    messages = list(protocol.from_wire(frame))
    if len(messages) != 1 or messages[0][0] != len(frame) or messages[0][1] is None:
        # The tests count these, so none is left out unseen.
        print(json.dumps({"frame": int(number), "fields": {"type": "not decoded"}}))
        continue
    header, item = messages[0][1]
    out = {"type": type(item).__name__}
    fields(header, "header", out)
    fields(item, "item", out)
    print(json.dumps({"frame": int(number), "fields": out}, sort_keys=True))
