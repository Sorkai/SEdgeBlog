// Print the theme runtime digest for the image build and for developers.
// The digest hashes the exact files that participate in Astro rendering, so a
// theme snapshot frozen by one image cannot be replayed by a different one.
import { runtimeDigest } from '../packages/theme-tools/src/index.ts';

process.stdout.write(runtimeDigest() + '\n');
