import ctypes as c
import io
import random
import sys
import unittest
from pathlib import Path
from struct import pack
from unittest.mock import Mock, patch

sys.path.insert(0, str(Path(__file__).parent))
from browser_frames import forward_controls, forward_inputs, frames, handshake, updates


class FrameTest(unittest.TestCase):
    def test_slow_viewer_skips_superseded_capture_and_stops_on_disconnect(self):
        screen = Mock(size=(1, 1), previous=None)
        screen.display.pending_events.return_value = True
        screen.capture.side_effect = [c.create_string_buffer(bytes([i]) * 4, 4) for i in range(4)]
        requests = Mock()
        requests.recv.side_effect = [b'\0', b'\1', b'']
        sent = []
        # The viewer asks for its next frame after a newer change has
        # arrived. Only the latest capture should enter the encoder.
        def encode(current, plan, width, compressor):
            return [current.raw]

        with patch('browser_frames.select.select', return_value=([], [], [])), \
             patch('browser_frames.time.monotonic', side_effect=[0, .050, .060]), \
             patch('browser_frames.rectangles', encode):
            frames(screen, requests, sent.append)
        self.assertEqual([packet[-4:] for packet in sent], [bytes(4), b'\x02' * 4])

    def test_rejection_closes_before_any_screen_data(self):
        version = b'RFB 003.008\n'
        challenge = b'x' * 16
        rejected = pack('!II', 1, 6) + b'denied'
        server = io.BytesIO(version + b'\x01\x02' + challenge + rejected + b'private')
        client = io.BytesIO(version + b'\x02' + b'y' * 16)
        sent, received = io.BytesIO(), io.BytesIO()
        self.assertFalse(handshake(server, client, sent.write, received.write))
        self.assertEqual(received.getvalue(), version + b'\x01\x02' + challenge + rejected)
        self.assertEqual(server.read(), b'private')

    def test_client_clipboard_and_key_after_encoding_negotiation(self):
        encodings = pack('!BBHii', 2, 0, 2, 7, -239)
        clipboard = pack('!B3xi', 6, -4) + b'data'
        key = pack('!BBHI', 4, 1, 0, ord('a'))
        client = io.BytesIO(encodings + clipboard + key)
        output = io.BytesIO()
        with self.assertRaises(EOFError):
            forward_inputs(client, output.write, None)
        self.assertEqual(output.getvalue(), pack('!BBHii', 2, 0, 2, 0, -239) + clipboard + key)

    def test_cursor_and_clipboard_survive_pixel_replacement(self):
        pixel = pack('!HHHHi', 0, 0, 1, 1, 0) + bytes(4)
        cursor = pack('!HHHHi', 0, 0, 1, 1, -239) + b'\xff' * 5
        clipboard = pack('!B3xi', 3, -4) + bytes(4)
        server = io.BytesIO(pack('!HH', 0, 2) + pixel + cursor + clipboard)
        output = io.BytesIO()
        with self.assertRaises(EOFError):
            forward_controls(server, output.write)
        self.assertEqual(output.getvalue(), pack('!HH', 0, 1) + cursor + clipboard)

    def test_scrolling_reconstructs_pixels_without_resending_page(self):
        width, height = 384, 480
        rng = random.Random(7)
        page = [rng.randbytes(width * 4) for _ in range(810)]
        # Fixed toolbar, stationary panel in the middle and a changing footer.
        def view(y):
            content = page[:40] + page[60+y:210+y] + page[210:250] + page[260+y:489+y] + [page[700+y]]
            return b''.join(page[i][:left] + row[left:right] + page[i][right:]
                            for i, row in enumerate(content))

        stride = width * 4
        for start, end, left, right in [(30, 41, 0, stride), (41, 30, 96, 1088), (0, 100, 0, 960)]:
            with self.subTest(start=start, end=end):
                prev, current = (c.create_string_buffer(view(i), stride * height) for i in (start, end))
                canvas = bytearray(prev)
                copied = 0
                for top, rows, shift, x1, x2 in updates(current, prev, stride, height):
                    if shift:
                        self.assertEqual((x1, x2), (left, right))
                        snapshot = bytes(canvas)
                        for i in range(top * stride, (top + rows) * stride, stride):
                            src = i + shift * stride
                            canvas[i+x1:i+x2] = snapshot[src+x1:src+x2]
                        copied += rows
                    else:
                        dst = slice(top * stride, (top + rows) * stride)
                        canvas[dst] = current[dst]
                self.assertTrue(canvas == current.raw)
                self.assertGreater(copied, 360 - 2 * abs(end - start))
        self.assertEqual(list(updates(current, current, stride, height)), [])

    def test_one_changed_pixel_is_preserved(self):
        a = c.create_string_buffer(1024)
        b = c.create_string_buffer(1024)
        b[511] = b"X"
        self.assertEqual(list(updates(b, a, 32, 32)), [(15, 1, 0, 0, 32)])


if __name__ == '__main__':
    unittest.main()
