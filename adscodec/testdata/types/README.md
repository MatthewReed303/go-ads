# Recorded type tables

Answers to a read of index group 0xF00E (`type-upload`) or 0xF00B (`symbol-upload`), byte for byte.

| File | Entries | Device | Source |
|---|---|---|---|
| `plc4x_twincat-3.1.4026_type-upload.bin` | 33, each whole, cut from a longer table | TwinCAT 3 user mode runtime 3.1.4026, AMS port 851 | [TwinCat3TypesTest.java](https://github.com/apache/plc4x/blob/bc5a0093a9a1b38bb4a3bdda570899aa814c66b8/plc4j/drivers/ads/src/test/java/org/apache/plc4x/java/ads/resolution/TwinCat3TypesTest.java) of Apache PLC4X, [Apache License 2.0](https://www.apache.org/licenses/LICENSE-2.0), Copyright 2017-2026 The Apache Software Foundation; its hexadecimal text was converted to binary. The program on the device is the [test project of ads-client](https://github.com/jisotalo/ads-client-test-plc-project), MIT License, Copyright (c) 2022 Jussi Isotalo |
| `plc4x_twincat-2.11.2623_type-upload.bin` | 12 | TwinCAT CE 2.11, PLC runtime 2.11.2623, AMS port 801 | [twincat2_tables_test.go](https://github.com/apache/plc4x/blob/9a44c409da465fcfd3d0d605ab30ebd99d8b8515/plc4go/internal/ads/twincat2_tables_test.go) of Apache PLC4X, with the same licence; its hexadecimal text was converted to binary |
| `plc4x_twincat-2.11.2623_symbol-upload.bin` | 26 symbols | The same | The same file |
| `beckhoff-dotnet_symbolic-server-8.0.123_type-upload.bin` | 16 | Beckhoff.TwinCAT.Ads.SymbolicServer 8.0.123 with the baseline fixture of [ads-interop](https://github.com/otfabric/ads-interop) v0.3.0 | Recorded by this project on 2026-12-25 |
| `beckhoff-dotnet_symbolic-server-8.0.123_methods-v0.10.0_type-upload.bin` | 14 | The same server with the fixture `methods` of ads-interop v0.10.0 | Recorded by this project on 2026-12-27 |
