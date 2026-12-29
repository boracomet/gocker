import os
import pathlib
import tempfile
import unittest
from unittest.mock import Mock, patch

import publish_site


@unittest.skipUnless(os.open in os.supports_dir_fd and hasattr(os, "O_NOFOLLOW"),
                     "requires directory-relative opens without following symlinks")
class PublisherFileTests(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        work = pathlib.Path(temp.name)
        self.site = work / "site"
        self.site.mkdir()
        self.img = self.site / "img"
        self.img.mkdir()
        self.outside = work / "outside"
        self.outside.mkdir()
        site = patch.object(publish_site, "SITE", self.site)
        site.start()
        self.addCleanup(site.stop)

    def test_regular_files_keep_their_payload_formats(self):
        (self.site / "index.html").write_bytes(b"<h1>Hello</h1>\r\n")
        (self.site / "style.css").write_bytes(b"body {}")
        (self.img / "icon.png").write_bytes(b"\x00\xff")
        kit, pages = publish_site.files()
        self.assertEqual(kit, [{"path": "img/icon.png", "data": "AP8="},
                               {"path": "style.css", "text": "body {}"}])
        self.assertEqual(pages, [{"path": "index.html", "html": "<h1>Hello</h1>\n"}])

    def test_linked_entries_stop_publishing_before_upload(self):
        target = self.outside / "asset"
        target.write_bytes(b"fixture")
        for name in ("index.html", "style.css", "asset.png", "directory"):
            with self.subTest(name=name):
                link = self.site / name
                directory = name == "directory"
                link.symlink_to(self.outside if directory else target, target_is_directory=directory)
                client = Mock()
                try:
                    with self.assertRaises(publish_site.Stop):
                        publish_site.publish(client, "", Mock(), Mock())
                    client.tool.assert_not_called()
                finally:
                    link.unlink()

    def test_icon_read_refuses_links_at_each_level(self):
        outside_img = self.outside / "img"
        outside_img.mkdir()
        outside_icon = outside_img / "icon.png"
        outside_icon.write_bytes(b"fixture")
        for path, target in ((self.img / "icon.png", outside_icon),
                             (self.img, outside_img), (self.site, self.outside)):
            with self.subTest(path=path):
                if path.is_dir():
                    path.rmdir()
                path.symlink_to(target, target_is_directory=target.is_dir())
                client = Mock()
                client.tool.return_value = {}
                with self.assertRaises(publish_site.Stop):
                    publish_site.once(client, Mock())
                client.tool.assert_called_once_with("get_settings")
                path.unlink()
