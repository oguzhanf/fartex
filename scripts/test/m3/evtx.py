# Generate native synthetic EVTX as in chainsaw/syntheticDumpEVTX. Distinct
# record identifiers make pressure originals unique within the same case.
import struct
import sys
from pathlib import Path
from zlib import crc32

directory = Path(sys.argv[1])
mixed = sys.argv[2] == "mixed"
positive = mixed or sys.argv[2] == "positive"
total = 1 if positive else int(sys.argv[2])
channel = "fartex_m3_fixture_marker" if positive else "Security"

def utf16(text):
    return struct.pack('<H', len(text)) + text.encode('utf-16-le')

def element(xml, base, name, content):
    start = len(xml)
    xml += b'\x01\0\0\0\0' + struct.pack('<I', base + start + 9)
    xml += b'\0' * 6 + utf16(name) + b'\0\0\x02'
    content(xml)
    xml += b'\x04'
    struct.pack_into('<I', xml, start + 1, len(xml) - start - 5)

for number in range(1, total + 1):
    records = 2 if mixed else (1 if positive else 128)
    first = records * (number - 1) + 1
    last = first + records - 1
    header = bytearray(4096)
    header[:8] = b'ElfFile\0'
    struct.pack_into('<QIHHHH', header, 24, last + 1, 128, 1, 3, 4096, 1)
    chunk = bytearray(65536)
    chunk[:8] = b'ElfChnk\0'
    struct.pack_into('<QQQQI', chunk, 8, first, last, first, last, 128)
    offset = 512
    for record in range(first, last + 1):
        if mixed and record == 2:
            channel = "Security"
        base = offset + 24
        xml = bytearray(b'\x0f\x01\x01\0')

        def system_fields(data):
            element(data, base, 'EventRecordID', lambda x: x.extend(b'\x05\x0a' + struct.pack('<Q', record)))
            element(data, base, 'EventID', lambda x: x.extend(b'\x05\x06' + struct.pack('<H', 4625)))
            element(data, base, 'Channel', lambda x: x.extend(b'\x05\x01' + utf16(channel)))

        element(xml, base, 'Event', lambda x: element(x, base, 'System', system_fields))
        xml += b'\0'
        size = (24 + len(xml) + 4 + 7) & ~7
        struct.pack_into('<IIQQ', chunk, offset, 0x2A2A, size, record, 134117424000000000)
        chunk[base:base + len(xml)] = xml
        struct.pack_into('<I', chunk, offset + size - 4, size)
        struct.pack_into('<I', chunk, 44, offset)
        offset += size
    struct.pack_into('<II', chunk, 48, offset, crc32(chunk[512:offset]))
    struct.pack_into('<I', chunk, 124, crc32(chunk[128:512], crc32(chunk[:120])))
    struct.pack_into('<I', header, 124, crc32(header[:120]))
    if positive:
        # Unused chunk space is outside the record and its checksum. YARA
        # must find these original bytes independently of the parsed channel.
        marker = b'fartex-m3-yara-fixture'
        assert offset < len(chunk) - len(marker)
        chunk[-len(marker):] = marker
    (directory / f'input-{number}').write_bytes(header + chunk)
