# Source and distribution licenses

Sigmo's original source code remains licensed under the [MIT License](LICENSE).

The unified Go binary links these libraries:

| Component | License | Source |
| --- | --- | --- |
| ts43-go | GNU GPL v3.0 | https://github.com/damonto/ts43-go |
| ims-go | GNU GPL v3.0 | https://github.com/damonto/ims-go |

When conveying a combined binary that incorporates these GPL libraries, follow
the GPLv3 requirements for the combination, including the applicable license
notices and access to its complete corresponding source and build instructions.
The MIT notices on Sigmo's original files remain applicable; the MIT license on
those files does not make the combined binary an MIT-only distribution. See the
[GNU licensing FAQ](https://www.gnu.org/licenses/gpl-faq.en.html#IfLibraryIsGPL).

The AMR codec ports in ims-go are distributed under the Apache License 2.0.
[AMR_LICENSES.txt](AMR_LICENSES.txt) contains the license and attribution notices.
It is available as a GitHub Release asset alongside the binaries and at
`/app/AMR_LICENSES.txt` in the Docker image. The gVisor netstack in ims-go also
carries its own Apache 2.0 notices.

Ensure the exact SDK versions referenced in `go.mod` are publicly downloadable
before releasing Sigmo binaries.
Include the appropriate notices and corresponding-source access with releases.
