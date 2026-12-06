namespace Neptune.Core;

// Comparison of fixed schema metadata, with the same historical whitespace
// and trailing-semicolon normalization. No prior schema decision is cached.
internal static class SchemaText
{
    internal static bool Equivalent(string left, string right)
    {
        if (string.Equals(left, right, StringComparison.Ordinal)) return true;
        var leftEnd = End(left);
        var rightEnd = End(right);
        var l = 0;
        var r = 0;
        while (true)
        {
            while (l < leftEnd && char.IsWhiteSpace(left[l])) l++;
            while (r < rightEnd && char.IsWhiteSpace(right[r])) r++;
            if (l == leftEnd || r == rightEnd) return l == leftEnd && r == rightEnd;
            if (left[l++] != right[r++]) return false;
        }
    }

    private static int End(string value)
    {
        var end = value.Length;
        while (end > 0 && (value[end - 1] == ';' || char.IsWhiteSpace(value[end - 1]))) end--;
        return end;
    }
}
