// SPDX-License-Identifier: Apache-2.0
// Copyright fartex contributors

rule fartex_m3_fixture
{
    meta:
        author = "fartex contributors"
        version = "1"
    strings:
        $marker = "fartex-m3-yara-fixture"
    condition:
        $marker
}
